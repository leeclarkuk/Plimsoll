// Package cloud follows Kubernetes ServiceAccounts to the AWS IAM roles
// that Crossplane provisions for them, and reads what those roles allow.
//
// It reads Upbound provider-aws managed resources, cluster-scoped
// (*.aws.upbound.io) or namespaced (*.aws.m.upbound.io):
//
//	iam:  Role, Policy, RolePolicyAttachment, RolePolicy
//	eks:  PodIdentityAssociation
//
// A ServiceAccount is linked to a role by the IRSA annotation
// eks.amazonaws.com/role-arn, by a trust policy whose web-identity "sub"
// condition names the account, or by an EKS Pod Identity association.
//
// The result is an upper bound: Deny statements, conditions, permission
// boundaries and SCPs are not subtracted, and NotAction/NotResource count
// as "*".
package cloud

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
)

// IRSAAnnotation links a ServiceAccount to an IAM role.
const IRSAAnnotation = "eks.amazonaws.com/role-arn"

// Statement is the Allow part of one IAM policy statement.
type Statement struct {
	Actions   []string `json:"actions"`
	Resources []string `json:"resources"`
}

// Grant is a statement a role holds, with the path inside AWS that gives
// it (attachment → policy).
type Grant struct {
	Statement Statement
	Path      string
}

// Link is a role a ServiceAccount can act as.
type Link struct {
	Role *Role
	// Via names the mechanism: irsa, pod-identity or trust-policy.
	Via string
	// By is the object that makes the link, if any.
	By string
}

// Role is an IAM role and everything attached to it.
type Role struct {
	Ref     string // IAMRole/name or IAMRole/ns/name
	AWSName string
	ns      string
	name    string
	trustSA []string // "sub" patterns that may assume it; "*" when unconditioned
	grants  []Grant
	// Unresolved lists attachments whose policy could not be read.
	Unresolved []string
}

// Grants returns what the role allows.
func (r *Role) Grants() []Grant { return r.grants }

// Index holds the IAM objects read from manifests.
type Index struct {
	roles    []*Role
	policies map[string]*policy // by ns/name
	pias     []pia
	pending  []attachment // resolved after all objects are read
	Warnings []string
}

type policy struct {
	ref, ns, name, externalName string
	stmts                       []Statement
}

// attachment gives a role a policy: a RolePolicyAttachment, a RolePolicy
// (inline), or an entry in a Role's managedPolicyArns.
type attachment struct {
	role                  *Role // set when the role is already known
	ns, roleName, roleRef string
	policyArn, policyRef  string
	inline                []Statement
	isInline              bool
	via, origin           string
}

type pia struct {
	ref, ns, sa, roleArn, roleRefNS, roleRefName string
}

// NewIndex returns an empty index.
func NewIndex() *Index { return &Index{policies: map[string]*policy{}} }

// IsAWS reports whether apiVersion belongs to a provider-aws group Plimsoll reads.
func IsAWS(apiVersion string) bool {
	g, _, _ := strings.Cut(apiVersion, "/")
	return g == "iam.aws.upbound.io" || g == "iam.aws.m.upbound.io" ||
		g == "eks.aws.upbound.io" || g == "eks.aws.m.upbound.io"
}

// Add records one object. Objects from other groups are ignored.
func (ix *Index) Add(obj map[string]any, origin string) {
	apiVersion, _ := obj["apiVersion"].(string)
	if !IsAWS(apiVersion) {
		return
	}
	kind, _ := obj["kind"].(string)
	name := str(obj, "metadata", "name")
	ns := str(obj, "metadata", "namespace")
	fp, _ := dig(obj, "spec", "forProvider").(map[string]any)
	ref := func(k string) string {
		if ns == "" {
			return k + "/" + name
		}
		return k + "/" + ns + "/" + name
	}
	warn := func(format string, args ...any) {
		ix.Warnings = append(ix.Warnings, fmt.Sprintf("%s: %s: ", origin, ref(kind))+fmt.Sprintf(format, args...))
	}
	switch {
	case strings.HasPrefix(apiVersion, "iam.") && kind == "Role":
		r := &Role{Ref: ref("IAMRole"), ns: ns, name: name, AWSName: externalName(obj, name)}
		if doc, ok := fp["assumeRolePolicy"]; ok {
			subs, err := parseTrust(doc)
			if err != nil {
				warn("assumeRolePolicy: %v", err)
			}
			r.trustSA = subs
		}
		for _, ip := range list(fp["inlinePolicy"]) {
			m, _ := ip.(map[string]any)
			stmts, err := parsePolicy(m["policy"])
			if err != nil {
				warn("inlinePolicy: %v", err)
				continue
			}
			n, _ := m["name"].(string)
			r.add(stmts, "inline policy "+n)
		}
		for _, arn := range strs(fp["managedPolicyArns"]) {
			ix.pending = append(ix.pending, attachment{role: r, ns: ns, policyArn: arn, via: r.Ref + ".managedPolicyArns", origin: origin})
		}
		ix.roles = append(ix.roles, r)
	case strings.HasPrefix(apiVersion, "iam.") && kind == "Policy":
		stmts, err := parsePolicy(fp["policy"])
		if err != nil {
			warn("policy: %v", err)
		}
		p := &policy{ref: ref("IAMPolicy"), ns: ns, name: name, externalName: annotation(obj, "crossplane.io/external-name"), stmts: stmts}
		ix.policies[ns+"/"+name] = p
	case strings.HasPrefix(apiVersion, "iam.") && kind == "RolePolicyAttachment":
		ix.pending = append(ix.pending, attachment{
			ns: ns, roleName: str(fp, "role"), roleRef: str(fp, "roleRef", "name"),
			policyArn: str(fp, "policyArn"), policyRef: str(fp, "policyArnRef", "name"),
			via: ref("RolePolicyAttachment"), origin: origin,
		})
	case strings.HasPrefix(apiVersion, "iam.") && kind == "RolePolicy":
		stmts, err := parsePolicy(fp["policy"])
		if err != nil {
			warn("policy: %v", err)
		}
		ix.pending = append(ix.pending, attachment{
			ns: ns, roleName: str(fp, "role"), roleRef: str(fp, "roleRef", "name"),
			inline: stmts, isInline: true, via: ref("RolePolicy"), origin: origin,
		})
	case strings.HasPrefix(apiVersion, "eks.") && kind == "PodIdentityAssociation":
		ix.pias = append(ix.pias, pia{
			ref: ref("PodIdentityAssociation"), ns: str(fp, "namespace"), sa: str(fp, "serviceAccount"),
			roleArn: str(fp, "roleArn"), roleRefNS: ns, roleRefName: str(fp, "roleArnRef", "name"),
		})
	}
}

// Resolve links attachments to roles. Call it once, after every Add.
func (ix *Index) Resolve() {
	for _, a := range ix.pending {
		r := a.role
		if r == nil {
			if r = ix.findRole(a.ns, a.roleRef, a.roleName); r == nil {
				ix.Warnings = append(ix.Warnings, fmt.Sprintf("%s: %s: role not found in the input", a.origin, a.via))
				continue
			}
		}
		if a.isInline {
			r.add(a.inline, a.via)
			continue
		}
		pol, label := ix.findPolicy(a)
		if pol == nil {
			r.Unresolved = append(r.Unresolved, a.via+" → "+label)
			continue
		}
		r.add(pol.stmts, a.via+" → "+pol.ref)
	}
	ix.pending = nil
}

func (r *Role) add(stmts []Statement, via string) {
	for _, s := range stmts {
		r.grants = append(r.grants, Grant{Statement: s, Path: via})
	}
}

func (ix *Index) findRole(ns, refName, awsName string) *Role {
	for _, r := range ix.roles {
		if refName != "" && r.name == refName && r.ns == ns {
			return r
		}
		if refName == "" && awsName != "" && r.AWSName == awsName {
			return r
		}
	}
	return nil
}

func (ix *Index) findPolicy(a attachment) (*policy, string) {
	ns, arn := a.ns, a.policyArn
	if n := a.policyRef; n != "" {
		if pol := ix.policies[ns+"/"+n]; pol != nil {
			return pol, ""
		}
		return nil, "IAMPolicy/" + n + " (not in the input)"
	}
	if arn == "" {
		return nil, "no policyArn (selectors are not supported)"
	}
	if stmts, ok := awsManaged[arn]; ok {
		return &policy{ref: arn, stmts: stmts}, ""
	}
	for _, pol := range ix.policies {
		if pol.externalName == arn || (pol.externalName == "" && path.Base(arn) == pol.name && pol.ns == ns) {
			return pol, ""
		}
	}
	return nil, arn + " (unknown policy)"
}

// LinksFor returns the roles a ServiceAccount can act as. roleARN is its
// IRSA annotation, if any.
func (ix *Index) LinksFor(ns, name, roleARN string) []Link {
	var out []Link
	seen := map[*Role]bool{}
	addLink := func(r *Role, via, by string) {
		if r != nil && !seen[r] {
			seen[r] = true
			out = append(out, Link{Role: r, Via: via, By: by})
		}
	}
	if roleARN != "" {
		addLink(ix.roleByARN(roleARN), "irsa", "")
	}
	for _, p := range ix.pias {
		if p.ns == ns && p.sa == name {
			r := ix.roleByARN(p.roleArn)
			if p.roleRefName != "" {
				r = ix.findRole(p.roleRefNS, p.roleRefName, "")
			}
			addLink(r, "pod-identity", p.ref)
		}
	}
	sub := "system:serviceaccount:" + ns + ":" + name
	for _, r := range ix.roles {
		for _, pat := range r.trustSA {
			if glob(pat, sub, true) {
				via := "trust-policy"
				if pat == "*" {
					via = "trust-policy with no sub condition"
				}
				addLink(r, via, "")
				break
			}
		}
	}
	return out
}

// MissingRole reports an IRSA annotation that names no role in the input.
func (ix *Index) MissingRole(roleARN string) bool {
	return roleARN != "" && ix.roleByARN(roleARN) == nil
}

func (ix *Index) roleByARN(arn string) *Role {
	if arn == "" {
		return nil
	}
	return ix.findRole("", "", path.Base(arn))
}

// awsManaged holds the AWS-managed policies Plimsoll knows. Any other
// managed policy is unresolved, so the check fails closed.
var awsManaged = map[string][]Statement{
	"arn:aws:iam::aws:policy/AdministratorAccess": {{Actions: []string{"*"}, Resources: []string{"*"}}},
	"arn:aws:iam::aws:policy/AmazonS3FullAccess":  {{Actions: []string{"s3:*", "s3-object-lambda:*"}, Resources: []string{"*"}}},
	"arn:aws:iam::aws:policy/AmazonS3ReadOnlyAccess": {{
		Actions:   []string{"s3:Get*", "s3:List*", "s3:Describe*", "s3-object-lambda:Get*", "s3-object-lambda:List*"},
		Resources: []string{"*"},
	}},
}

// policyDoc is an IAM policy document.
type policyDoc struct {
	Statement oneOrMany[rawStmt] `json:"Statement"`
}

type rawStmt struct {
	Effect      string                    `json:"Effect"`
	Action      oneOrMany[string]         `json:"Action"`
	NotAction   oneOrMany[string]         `json:"NotAction"`
	Resource    oneOrMany[string]         `json:"Resource"`
	NotResource oneOrMany[string]         `json:"NotResource"`
	Condition   map[string]map[string]any `json:"Condition"`
	Principal   any                       `json:"Principal"`
}

type oneOrMany[T any] []T

func (o *oneOrMany[T]) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '[' {
		return json.Unmarshal(b, (*[]T)(o))
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*o = []T{v}
	return nil
}

func decodeDoc(doc any) (*policyDoc, error) {
	var raw []byte
	switch d := doc.(type) {
	case nil:
		return &policyDoc{}, nil
	case string:
		raw = []byte(d)
	default: // written as YAML instead of a JSON string
		var err error
		if raw, err = json.Marshal(d); err != nil {
			return nil, err
		}
	}
	var pd policyDoc
	if err := json.Unmarshal(raw, &pd); err != nil {
		return nil, err
	}
	return &pd, nil
}

// parsePolicy returns the Allow statements of a policy document.
func parsePolicy(doc any) ([]Statement, error) {
	pd, err := decodeDoc(doc)
	if err != nil {
		return nil, err
	}
	var out []Statement
	for _, s := range pd.Statement {
		if !strings.EqualFold(s.Effect, "Allow") {
			continue
		}
		st := Statement{Actions: s.Action, Resources: s.Resource}
		if len(s.NotAction) > 0 || len(st.Actions) == 0 {
			st.Actions = []string{"*"}
		}
		if len(s.NotResource) > 0 || len(st.Resources) == 0 {
			st.Resources = []string{"*"}
		}
		out = append(out, st)
	}
	return out, nil
}

// parseTrust returns the service-account "sub" patterns a trust policy
// lets assume the role by web identity; "*" when no sub condition limits it.
func parseTrust(doc any) ([]string, error) {
	pd, err := decodeDoc(doc)
	if err != nil {
		return nil, err
	}
	var subs []string
	for _, s := range pd.Statement {
		if !strings.EqualFold(s.Effect, "Allow") {
			continue
		}
		web := false
		for _, a := range s.Action {
			if glob(a, "sts:AssumeRoleWithWebIdentity", false) {
				web = true
			}
		}
		if !web || !federatedOIDC(s.Principal) {
			continue
		}
		found := false
		for op, conds := range s.Condition {
			if !strings.Contains(op, "StringEquals") && !strings.Contains(op, "StringLike") {
				continue
			}
			for k, v := range conds {
				if !strings.HasSuffix(k, ":sub") {
					continue
				}
				found = true
				for _, val := range strs(v) {
					if strings.Contains(op, "StringEquals") {
						val = strings.ReplaceAll(val, "*", "\x00") // literal
					}
					subs = append(subs, val)
				}
			}
		}
		if !found {
			subs = append(subs, "*")
		}
	}
	return subs, nil
}

func federatedOIDC(p any) bool {
	m, ok := p.(map[string]any)
	if !ok {
		return p == "*"
	}
	_, ok = m["Federated"]
	return ok
}

// glob matches s against pattern p, where * matches any run and ? one
// character, as IAM does.
func glob(p, s string, caseSensitive bool) bool {
	if !caseSensitive {
		p, s = strings.ToLower(p), strings.ToLower(s)
	}
	for len(p) > 0 {
		switch p[0] {
		case '*':
			for i := 0; i <= len(s); i++ {
				if glob(p[1:], s[i:], true) {
					return true
				}
			}
			return false
		case '?':
			if s == "" {
				return false
			}
		default:
			if s == "" || s[0] != p[0] {
				return false
			}
		}
		p, s = p[1:], s[1:]
	}
	return s == ""
}

// Covers reports whether pattern p matches everything pattern q matches.
// A wildcard in q is only covered by a wildcard in p that absorbs it.
func Covers(p, q string, caseSensitive bool) bool { return glob(p, q, caseSensitive) }

// Overlaps reports whether patterns p and q can match the same string. It
// is conservative: patterns that both contain * overlap when the literal
// text before their first * is compatible.
func Overlaps(p, q string, caseSensitive bool) bool {
	if !caseSensitive {
		p, q = strings.ToLower(p), strings.ToLower(q)
	}
	pi, qi := strings.IndexAny(p, "*?"), strings.IndexAny(q, "*?")
	switch {
	case pi < 0 && qi < 0:
		return p == q
	case pi < 0:
		return glob(q, p, true)
	case qi < 0:
		return glob(p, q, true)
	}
	a, b := p[:pi], q[:qi]
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

func externalName(obj map[string]any, fallback string) string {
	if n := annotation(obj, "crossplane.io/external-name"); n != "" {
		return n
	}
	return fallback
}

func annotation(obj map[string]any, key string) string {
	return str(obj, "metadata", "annotations", key)
}

func dig(m any, keys ...string) any {
	for _, k := range keys {
		mm, ok := m.(map[string]any)
		if !ok {
			return nil
		}
		m = mm[k]
	}
	return m
}

func str(m any, keys ...string) string {
	s, _ := dig(m, keys...).(string)
	return s
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

func strs(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		var out []string
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
