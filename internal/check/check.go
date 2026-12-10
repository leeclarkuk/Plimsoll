// Package check compares each Agent's effective reach with its intent.
package check

import (
	"fmt"
	"sort"
	"strings"

	"github.com/leeclarkuk/Lift/pkg/graph"
	"github.com/leeclarkuk/Lift/pkg/model"

	"github.com/leeclarkuk/Plimsoll/api/v1alpha1"
	"github.com/leeclarkuk/Plimsoll/internal/load"
)

// Result is the verdict for one Agent.
type Result struct {
	Agent        string               `json:"agent"`
	Intent       string               `json:"intent,omitempty"`
	WithinIntent bool                 `json:"withinIntent"`
	Identities   []string             `json:"identities"`
	Violations   []v1alpha1.Violation `json:"violations,omitempty"`
}

// Report is the verdict for every Agent in the input.
type Report struct {
	Agents   []Result `json:"agents"`
	Warnings []string `json:"warnings,omitempty"`
}

// Failed reports whether any Agent exceeds its intent.
func (r *Report) Failed() bool {
	for _, a := range r.Agents {
		if !a.WithinIntent {
			return true
		}
	}
	return false
}

// Run checks every Agent in the input.
func Run(in *load.Input) *Report {
	g := graph.Build(in.Snapshot)
	rep := &Report{Warnings: in.Warnings}
	known := map[string]bool{}
	for _, sa := range in.Snapshot.ServiceAccounts {
		known[sa.Namespace+"/"+sa.Name] = true
	}
	for _, a := range in.Agents {
		res := agent(g, in, a, known, &rep.Warnings)
		rep.Agents = append(rep.Agents, res)
	}
	return rep
}

// hop is one identity the agent acts through, with how it gets there.
type hop struct {
	prefix string // "Agent/ns/a → McpServer/ns/s"
	sa     model.SubjectRef
}

func agent(g *graph.Graph, in *load.Input, a v1alpha1.Agent, knownSA map[string]bool, warnings *[]string) Result {
	ns := a.Metadata.Namespace
	self := "Agent/" + ns + "/" + a.Metadata.Name
	res := Result{Agent: self, Intent: a.Spec.Intent.Description}

	var hops []hop
	if a.Spec.ServiceAccountName != "" {
		hops = append(hops, hop{prefix: self, sa: model.SubjectRef{Kind: model.SubjectServiceAccount, Namespace: ns, Name: a.Spec.ServiceAccountName}})
	}
	for _, ref := range a.Spec.McpServers {
		sns := ref.Namespace
		if sns == "" {
			sns = ns
		}
		srv, ok := in.McpServers[sns+"/"+ref.Name]
		step := self + " → McpServer/" + sns + "/" + ref.Name
		if !ok {
			res.Violations = append(res.Violations, v1alpha1.Violation{
				Kind: v1alpha1.ViolationUnresolved, Target: v1alpha1.TargetKubernetes, Summary: "McpServer not found, so its reach is unknown", Path: step,
			})
			continue
		}
		saName, err := serverSA(in.Snapshot, srv)
		if err != nil {
			res.Violations = append(res.Violations, v1alpha1.Violation{
				Kind: v1alpha1.ViolationUnresolved, Target: v1alpha1.TargetKubernetes, Summary: err.Error(), Path: step,
			})
			continue
		}
		hops = append(hops, hop{prefix: step, sa: model.SubjectRef{Kind: model.SubjectServiceAccount, Namespace: sns, Name: saName}})
	}

	allow := withDefaultNamespace(a.Spec.Intent.Allow, ns)
	deny := a.Spec.Intent.Deny
	seen := map[string]bool{}
	add := func(v v1alpha1.Violation) {
		k := v.Target + "|" + string(v.Kind) + "|" + v.Summary + "|" + v.Path
		if !seen[k] {
			seen[k] = true
			res.Violations = append(res.Violations, v)
		}
	}
	aws := newAWSCheck(in, a.Spec.Intent.Cloud)
	for _, h := range hops {
		res.Identities = append(res.Identities, h.sa.String())
		if !knownSA[h.sa.Namespace+"/"+h.sa.Name] {
			*warnings = append(*warnings, fmt.Sprintf("%s: %s is not in the input; only bindings shown in the input are counted", self, h.sa))
		}
		eff := g.Effective(h.sa)
		for _, gr := range eff.Grants {
			for _, v := range judge(gr, allow, deny) {
				v.Target = v1alpha1.TargetKubernetes
				v.Path = h.prefix + " → " + h.sa.String() + " → " + gr.Path.String()
				v.Escalated = gr.Path.Escalated()
				add(v)
			}
		}
		for _, v := range adminRoutes(g, h, eff, allow, deny) {
			add(v)
		}
		for _, v := range aws.violations(h, eff) {
			add(v)
		}
	}
	res.Violations = dropAdminNoise(res.Violations)
	sort.SliceStable(res.Violations, func(i, j int) bool {
		return rank(res.Violations[i]) < rank(res.Violations[j])
	})
	res.WithinIntent = len(res.Violations) == 0
	return res
}

func serverSA(snap *model.Snapshot, s v1alpha1.McpServer) (string, error) {
	switch {
	case s.Spec.ServiceAccountName != "" && s.Spec.WorkloadRef != nil:
		return "", fmt.Errorf("McpServer sets both serviceAccountName and workloadRef")
	case s.Spec.ServiceAccountName != "":
		return s.Spec.ServiceAccountName, nil
	case s.Spec.WorkloadRef != nil:
		for _, w := range snap.Workloads {
			if w.Kind == s.Spec.WorkloadRef.Kind && w.Name == s.Spec.WorkloadRef.Name && w.Namespace == s.Metadata.Namespace {
				if w.ServiceAccount == "" {
					return "default", nil
				}
				return w.ServiceAccount, nil
			}
		}
		return "", fmt.Errorf("workload %s/%s/%s not found, so the server's identity is unknown",
			s.Spec.WorkloadRef.Kind, s.Metadata.Namespace, s.Spec.WorkloadRef.Name)
	default:
		return "", fmt.Errorf("McpServer sets neither serviceAccountName nor workloadRef")
	}
}

func withDefaultNamespace(rules []v1alpha1.Rule, ns string) []v1alpha1.Rule {
	out := make([]v1alpha1.Rule, len(rules))
	for i, r := range rules {
		if len(r.Namespaces) == 0 && len(r.NonResourceURLs) == 0 {
			r.Namespaces = []string{ns}
		}
		out[i] = r
	}
	return out
}

// adminRoutes finds other routes to cluster-admin. Lift records each grant
// once, along its first path, so a second identity that is cluster-admin
// would go unreported; this lists every reachable identity whose own
// bindings make it cluster-admin.
func adminRoutes(g *graph.Graph, h hop, eff *graph.Effective, allow, deny []v1alpha1.Rule) []v1alpha1.Violation {
	var out []v1alpha1.Violation
	for _, r := range eff.Reaches {
		if r.Subject.Kind != model.SubjectServiceAccount {
			continue
		}
		for _, gr := range g.Effective(r.Subject).Grants {
			if gr.Path.Escalated() || gr.Namespace != "" || !isAllAccess(gr.Rule) {
				continue
			}
			for _, v := range judge(gr, allow, deny) {
				v.Target, v.Escalated = v1alpha1.TargetKubernetes, true
				v.Path = h.prefix + " → " + h.sa.String() + " → " + r.Path.String() + " → " + gr.Path.String()
				out = append(out, v)
			}
			break
		}
	}
	return out
}

func isAllAccess(r model.PolicyRule) bool {
	return len(r.NonResourceURLs) == 0 && contains(r.Verbs, "*") && contains(r.APIGroups, "*") &&
		contains(r.Resources, "*") && len(r.ResourceNames) == 0
}

// maxAdminPaths is how many distinct routes to cluster-admin are reported.
const maxAdminPaths = 3

// dropAdminNoise keeps reports readable once an Agent reaches
// cluster-admin. Everything else it can do in Kubernetes is implied, so it
// keeps the shortest few cluster-admin paths (each through a different
// identity) and the Kubernetes grants that need no escalation: the agent's
// own, which are what to fix first. AWS and unresolved findings are kept.
func dropAdminNoise(vs []v1alpha1.Violation) []v1alpha1.Violation {
	isAdmin := func(v v1alpha1.Violation) bool {
		return v.Target == v1alpha1.TargetKubernetes && strings.HasPrefix(v.Summary, "cluster-admin")
	}
	var admins []int
	for i, v := range vs {
		if isAdmin(v) {
			admins = append(admins, i)
		}
	}
	if len(admins) == 0 {
		return vs
	}
	sort.SliceStable(admins, func(a, b int) bool {
		pa, pb := vs[admins[a]].Path, vs[admins[b]].Path
		if ha, hb := hops(pa), hops(pb); ha != hb {
			return ha < hb
		}
		return pa < pb
	})
	keep, via := map[int]bool{}, map[string]bool{}
	for _, i := range admins {
		k := firstEscalation(vs[i].Path)
		if via[k] || len(keep) == maxAdminPaths {
			continue
		}
		via[k], keep[i] = true, true
	}
	var out []v1alpha1.Violation
	for i, v := range vs {
		switch {
		case keep[i]:
		case v.Target != v1alpha1.TargetKubernetes, v.Kind == v1alpha1.ViolationUnresolved:
		case isAdmin(v), v.Escalated:
			continue
		}
		out = append(out, v)
	}
	return out
}

func hops(path string) int {
	return strings.Count(path, " → ") + strings.Count(path, "⇒[")
}

// firstEscalation is the identity a path first escalates to, or the whole
// path when it has no escalation.
func firstEscalation(path string) string {
	i := strings.Index(path, "⇒[")
	if i < 0 {
		return path
	}
	rest := path[i:]
	if j := strings.Index(rest, " → "); j >= 0 {
		rest = rest[:j]
	}
	if j := strings.Index(rest[2:], " ⇒["); j >= 0 {
		rest = rest[:j+2]
	}
	return rest
}

// rank orders violations worst first.
func rank(v v1alpha1.Violation) int {
	switch {
	case v.Kind == v1alpha1.ViolationUnresolved:
		return 0
	case strings.HasPrefix(v.Summary, "cluster-admin"), strings.HasPrefix(v.Summary, "AWS admin"),
		strings.HasPrefix(v.Summary, "IAM write through Crossplane"):
		return 1
	case v.Kind == v1alpha1.ViolationDenied:
		return 2
	case strings.HasPrefix(v.Summary, "admin of"):
		return 3
	case v.Escalated:
		return 4
	default:
		return 5
	}
}

// atom is one verb on one group/resource in one scope.
type atom struct {
	verb, group, resource, ns string
	names                     []string
	url                       string
}

// judge splits a grant into atoms and returns a violation for the atoms
// the intent does not allow, and one for those it denies.
func judge(gr graph.Grant, allow, deny []v1alpha1.Rule) []v1alpha1.Violation {
	r := gr.Rule
	var atoms []atom
	if len(r.NonResourceURLs) > 0 {
		for _, v := range r.Verbs {
			for _, u := range r.NonResourceURLs {
				atoms = append(atoms, atom{verb: v, url: u})
			}
		}
	} else {
		groups := r.APIGroups
		if len(groups) == 0 {
			groups = []string{""}
		}
		for _, v := range r.Verbs {
			for _, g := range groups {
				for _, res := range r.Resources {
					atoms = append(atoms, atom{verb: v, group: g, resource: res, ns: gr.Namespace, names: r.ResourceNames})
				}
			}
		}
	}

	var excess, denied []atom
	for _, at := range atoms {
		if ambient(at) {
			continue
		}
		if matchesAny(at, deny) {
			denied = append(denied, at)
			continue
		}
		if !coveredByAny(at, allow) {
			excess = append(excess, at)
		}
	}
	var out []v1alpha1.Violation
	if len(denied) > 0 {
		out = append(out, v1alpha1.Violation{Kind: v1alpha1.ViolationDenied, Summary: describe(r, gr.Namespace, denied)})
	}
	if len(excess) > 0 {
		out = append(out, v1alpha1.Violation{Kind: v1alpha1.ViolationExcess, Summary: describe(r, gr.Namespace, excess)})
	}
	return out
}

// ambient is access every authenticated identity has in a normal cluster:
// API discovery and asking what it may do.
func ambient(a atom) bool {
	if a.url != "" {
		if a.verb != "get" {
			return false
		}
		for _, p := range []string{"/api", "/apis", "/version", "/healthz", "/livez", "/readyz", "/openapi",
			"/.well-known/openid-configuration", "/openid/v1/jwks"} {
			if a.url == p || strings.HasPrefix(a.url, p+"/") {
				return true
			}
		}
		return false
	}
	switch {
	case a.verb == "create" && a.group == "authorization.k8s.io" &&
		(a.resource == "selfsubjectaccessreviews" || a.resource == "selfsubjectrulesreviews"):
		return true
	case a.verb == "create" && a.group == "authentication.k8s.io" && a.resource == "selfsubjectreviews":
		return true
	case a.group == "certificates.k8s.io" && a.resource == "clustertrustbundles" &&
		(a.verb == "get" || a.verb == "list" || a.verb == "watch"):
		return true // system:cluster-trust-bundle-discovery: public CA bundles
	}
	return false
}

func coveredByAny(a atom, rules []v1alpha1.Rule) bool {
	for _, r := range rules {
		if covers(r, a) {
			return true
		}
	}
	return false
}

// covers reports whether rule r allows everything atom a allows. A
// wildcard in a only fits a wildcard in r.
func covers(r v1alpha1.Rule, a atom) bool {
	if !coversValue(r.Verbs, a.verb) {
		return false
	}
	if a.url != "" {
		for _, p := range r.NonResourceURLs {
			if p == "*" || p == a.url || (strings.HasSuffix(p, "*") && !strings.Contains(a.url, "*") && strings.HasPrefix(a.url, strings.TrimSuffix(p, "*"))) {
				return true
			}
		}
		return false
	}
	groups := r.APIGroups
	if len(groups) == 0 {
		groups = []string{""}
	}
	if !coversValue(groups, a.group) || !coversResource(r.Resources, a.resource) {
		return false
	}
	if len(r.ResourceNames) > 0 {
		if len(a.names) == 0 {
			return false
		}
		for _, n := range a.names {
			if !contains(r.ResourceNames, n) {
				return false
			}
		}
	}
	if contains(r.Namespaces, "*") {
		return true
	}
	return a.ns != "" && contains(r.Namespaces, a.ns)
}

func coversValue(allowed []string, v string) bool {
	return contains(allowed, "*") || (v != "*" && contains(allowed, v))
}

func coversResource(allowed []string, res string) bool {
	for _, p := range allowed {
		switch {
		case p == "*", p == res:
			return true
		case strings.HasSuffix(p, "/*") && !strings.Contains(res, "*") && strings.HasPrefix(res, strings.TrimSuffix(p, "*")):
			return true
		}
	}
	return false
}

func matchesAny(a atom, rules []v1alpha1.Rule) bool {
	for _, r := range rules {
		if overlaps(r, a) {
			return true
		}
	}
	return false
}

// overlaps reports whether rule r and atom a share any request.
func overlaps(r v1alpha1.Rule, a atom) bool {
	if !overlapValue(r.Verbs, a.verb) {
		return false
	}
	if a.url != "" {
		for _, p := range r.NonResourceURLs {
			if globOverlap(p, a.url) {
				return true
			}
		}
		return false
	}
	if len(r.Resources) == 0 {
		return false
	}
	groups := r.APIGroups
	if len(groups) == 0 {
		groups = []string{"*"}
	}
	if !overlapValue(groups, a.group) {
		return false
	}
	resOK := false
	for _, p := range r.Resources {
		if globOverlap(p, a.resource) {
			resOK = true
			break
		}
	}
	if !resOK {
		return false
	}
	if len(r.Namespaces) == 0 || contains(r.Namespaces, "*") || a.ns == "" {
		return true
	}
	return contains(r.Namespaces, a.ns)
}

func overlapValue(list []string, v string) bool {
	return v == "*" || contains(list, "*") || contains(list, v)
}

// globOverlap reports whether two patterns, each "*", "x/*", "*/y" or
// literal, can match the same string.
func globOverlap(p, q string) bool {
	if p == "*" || q == "*" || p == q {
		return true
	}
	return segMatch(p, q) && segMatch(q, p)
}

func segMatch(p, q string) bool {
	pp, qq := strings.SplitN(p, "/", 2), strings.SplitN(q, "/", 2)
	if pp[0] != "*" && qq[0] != "*" && pp[0] != qq[0] {
		return false
	}
	if len(pp) != len(qq) {
		return false
	}
	return len(pp) == 1 || pp[1] == "*" || qq[1] == "*" || pp[1] == qq[1]
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// describe summarises the offending part of a grant.
func describe(r model.PolicyRule, ns string, atoms []atom) string {
	if isAllAccess(r) {
		if ns == "" {
			return "cluster-admin (every verb on every resource, cluster-wide)"
		}
		return "admin of namespace " + ns + " (every verb on every resource)"
	}
	verbs, things := map[string]bool{}, map[string]bool{}
	for _, a := range atoms {
		verbs[a.verb] = true
		switch {
		case a.url != "":
			things[a.url] = true
		case a.group == "":
			things[a.resource] = true
		default:
			things[a.resource+"."+a.group] = true
		}
	}
	scope := "cluster-wide"
	if len(r.NonResourceURLs) > 0 {
		scope = "on the API server"
	} else if ns != "" {
		scope = "in " + ns
	}
	s := strings.Join(keys(verbs), ",") + " " + strings.Join(keys(things), ",")
	if len(r.ResourceNames) > 0 {
		s += " (named " + strings.Join(r.ResourceNames, ",") + ")"
	}
	return s + " " + scope
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
