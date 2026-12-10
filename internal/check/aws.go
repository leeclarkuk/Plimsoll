package check

import (
	"sort"
	"strings"

	"github.com/leeclarkuk/Lift/pkg/graph"
	"github.com/leeclarkuk/Lift/pkg/model"

	"github.com/leeclarkuk/Plimsoll/api/v1alpha1"
	"github.com/leeclarkuk/Plimsoll/internal/cloud"
	"github.com/leeclarkuk/Plimsoll/internal/load"
)

// crossplaneIAM are the Crossplane resources that write AWS IAM. Whoever
// can create or change them can grant any AWS permission the provider's
// own credentials hold.
var crossplaneIAM = []struct{ group, resource string }{
	{"iam.aws.upbound.io", "roles"},
	{"iam.aws.upbound.io", "policies"},
	{"iam.aws.upbound.io", "rolepolicyattachments"},
	{"iam.aws.upbound.io", "rolepolicies"},
	{"iam.aws.m.upbound.io", "roles"},
	{"iam.aws.m.upbound.io", "policies"},
	{"iam.aws.m.upbound.io", "rolepolicyattachments"},
	{"iam.aws.m.upbound.io", "rolepolicies"},
}

type awsCheck struct {
	in     *load.Input
	intent v1alpha1.CloudIntent
}

func newAWSCheck(in *load.Input, intent v1alpha1.CloudIntent) *awsCheck {
	return &awsCheck{in: in, intent: intent}
}

// violations follows identity h, and every service account it can become,
// to the IAM roles linked to them.
func (c *awsCheck) violations(h hop, eff *graph.Effective) []v1alpha1.Violation {
	var out []v1alpha1.Violation
	base := h.prefix + " → " + h.sa.String()

	if v, ok := c.iamWrite(base, eff); ok {
		out = append(out, v)
	}

	type reached struct {
		sa   model.SubjectRef
		path string
		esc  bool
	}
	targets := []reached{{sa: h.sa, path: base}}
	for _, r := range eff.Reaches {
		if r.Subject.Kind == model.SubjectServiceAccount {
			targets = append(targets, reached{sa: r.Subject, path: base + " → " + r.Path.String(), esc: r.Path.Escalated()})
		}
	}
	seenRole := map[*cloud.Role]bool{}
	for _, t := range targets {
		arn := c.in.RoleARNs[t.sa.Namespace+"/"+t.sa.Name]
		if c.in.AWS.MissingRole(arn) {
			out = append(out, v1alpha1.Violation{
				Kind: v1alpha1.ViolationUnresolved, Target: v1alpha1.TargetAWS, Escalated: t.esc,
				Summary: "IAM role " + arn + " is not in the input, so its AWS reach is unknown",
				Path:    t.path + " ⇒[irsa] " + arn,
			})
		}
		for _, l := range c.in.AWS.LinksFor(t.sa.Namespace, t.sa.Name, arn) {
			if seenRole[l.Role] { // the nearest identity's path is enough
				continue
			}
			seenRole[l.Role] = true
			link := t.path + " ⇒[" + l.Via + "] "
			if l.By != "" {
				link += l.By + " → "
			}
			link += l.Role.Ref
			for _, u := range l.Role.Unresolved {
				out = append(out, v1alpha1.Violation{
					Kind: v1alpha1.ViolationUnresolved, Target: v1alpha1.TargetAWS, Escalated: t.esc,
					Summary: "a policy attached to " + l.Role.Ref + " could not be read, so its AWS reach is unknown",
					Path:    link + " → " + u,
				})
			}
			for _, gr := range l.Role.Grants() {
				for _, v := range c.judge(gr.Statement) {
					v.Target, v.Escalated = v1alpha1.TargetAWS, t.esc
					v.Path = link + " → " + gr.Path
					out = append(out, v)
				}
			}
		}
	}
	return out
}

// iamWrite reports Kubernetes access that rewrites AWS IAM through
// Crossplane, unless the intent allows every AWS action.
func (c *awsCheck) iamWrite(base string, eff *graph.Effective) (v1alpha1.Violation, bool) {
	if c.allowed("*", "*") {
		return v1alpha1.Violation{}, false
	}
	for _, x := range crossplaneIAM {
		for _, verb := range []string{"create", "update", "patch"} {
			grants := eff.Covering(graph.Request{Verb: verb, APIGroup: x.group, Resource: x.resource})
			if len(grants) == 0 {
				continue
			}
			return v1alpha1.Violation{
				Kind: v1alpha1.ViolationExcess, Target: v1alpha1.TargetAWS, Escalated: grants[0].Path.Escalated(),
				Summary: "IAM write through Crossplane (" + verb + " " + x.resource + "." + x.group +
					"): can grant itself anything the provider's credentials can",
				Path: base + " → " + grants[0].Path.String(),
			}, true
		}
	}
	return v1alpha1.Violation{}, false
}

// judge compares one Allow statement with the cloud intent.
func (c *awsCheck) judge(s cloud.Statement) []v1alpha1.Violation {
	var excess, denied []pair
	for _, a := range s.Actions {
		for _, r := range s.Resources {
			switch {
			case c.denied(a, r):
				denied = append(denied, pair{a, r})
			case !c.allowed(a, r):
				excess = append(excess, pair{a, r})
			}
		}
	}
	var out []v1alpha1.Violation
	if len(denied) > 0 {
		out = append(out, v1alpha1.Violation{Kind: v1alpha1.ViolationDenied, Summary: describeAWS(denied)})
	}
	if len(excess) > 0 {
		out = append(out, v1alpha1.Violation{Kind: v1alpha1.ViolationExcess, Summary: describeAWS(excess)})
	}
	return out
}

type pair struct{ action, resource string }

func (c *awsCheck) allowed(action, resource string) bool {
	for _, r := range c.intent.Allow {
		if anyCovers(r.Actions, action, false) && anyCovers(orStar(r.Resources), resource, true) {
			return true
		}
	}
	return false
}

func (c *awsCheck) denied(action, resource string) bool {
	for _, r := range c.intent.Deny {
		if anyOverlaps(r.Actions, action, false) && anyOverlaps(orStar(r.Resources), resource, true) {
			return true
		}
	}
	return false
}

func anyCovers(pats []string, v string, cs bool) bool {
	for _, p := range pats {
		if cloud.Covers(p, v, cs) {
			return true
		}
	}
	return false
}

func anyOverlaps(pats []string, v string, cs bool) bool {
	for _, p := range pats {
		if cloud.Overlaps(p, v, cs) {
			return true
		}
	}
	return false
}

func orStar(l []string) []string {
	if len(l) == 0 {
		return []string{"*"}
	}
	return l
}

func describeAWS(ps []pair) string {
	acts, ress := map[string]bool{}, map[string]bool{}
	for _, p := range ps {
		acts[p.action] = true
		ress[p.resource] = true
	}
	if acts["*"] && ress["*"] {
		return "AWS admin (every action on every resource)"
	}
	a, r := keys(acts), keys(ress)
	sort.Strings(a)
	res := strings.Join(r, ",")
	if res == "*" {
		res = "every resource"
	}
	return strings.Join(a, ",") + " on " + res
}
