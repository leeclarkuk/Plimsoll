package check

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/leeclarkuk/Lift/pkg/model"

	"github.com/leeclarkuk/Plimsoll/api/v1alpha1"
	"github.com/leeclarkuk/Plimsoll/internal/load"
)

func runOn(t *testing.T, paths ...string) *Report {
	t.Helper()
	in, err := load.Files(paths, "default")
	if err != nil {
		t.Fatal(err)
	}
	return Run(in)
}

func byName(t *testing.T, rep *Report, agent string) Result {
	t.Helper()
	for _, a := range rep.Agents {
		if a.Agent == agent {
			return a
		}
	}
	t.Fatalf("no result for %s", agent)
	return Result{}
}

func TestDemo(t *testing.T) {
	rep := runOn(t, "../../examples/demo")
	if !rep.Failed() {
		t.Fatal("demo should fail")
	}
	safe := byName(t, rep, "Agent/payments/triage-safe")
	if !safe.WithinIntent {
		t.Fatalf("triage-safe should be within intent, got %+v", safe.Violations)
	}
	bad := byName(t, rep, "Agent/payments/triage")
	if bad.WithinIntent || len(bad.Violations) == 0 {
		t.Fatal("triage should exceed its intent")
	}
	top := bad.Violations[0]
	want := "Agent/payments/triage → McpServer/mcp-tools/kubectl → ServiceAccount/mcp-tools/ops-tools → ⇒[create-workload in ops] ServiceAccount/ops/backup-runner → ClusterRoleBinding/backup-runner-admin → ClusterRole/cluster-admin"
	if !strings.HasPrefix(top.Summary, "cluster-admin") || top.Path != want || !top.Escalated {
		t.Fatalf("top violation = %+v\nwant path %s", top, want)
	}
	for _, v := range bad.Violations {
		if strings.Contains(v.Summary, "API server") {
			t.Errorf("cluster-admin's URL rule should be folded into the cluster-admin violation: %+v", v)
		}
	}
}

func write(t *testing.T, yaml string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "in.yaml")
	if err := os.WriteFile(p, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestUnresolvedFailsClosed(t *testing.T) {
	p := write(t, `
apiVersion: plimsoll.dev/v1alpha1
kind: Agent
metadata: {name: a, namespace: x}
spec:
  mcpServers: [{name: missing}]
  intent: {}
---
apiVersion: plimsoll.dev/v1alpha1
kind: McpServer
metadata: {name: ghost, namespace: x}
spec:
  workloadRef: {kind: Deployment, name: nope}
---
apiVersion: plimsoll.dev/v1alpha1
kind: Agent
metadata: {name: b, namespace: x}
spec:
  mcpServers: [{name: ghost}]
  intent: {}
`)
	rep := runOn(t, p)
	for _, name := range []string{"Agent/x/a", "Agent/x/b"} {
		r := byName(t, rep, name)
		if r.WithinIntent || r.Violations[0].Kind != v1alpha1.ViolationUnresolved {
			t.Errorf("%s: want an Unresolved violation, got %+v", name, r.Violations)
		}
	}
}

func TestDenyBeatsAllow(t *testing.T) {
	p := write(t, `
apiVersion: v1
kind: ServiceAccount
metadata: {name: s, namespace: x}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: r, namespace: x}
rules: [{apiGroups: [""], resources: [secrets, configmaps], verbs: [get]}]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: rb, namespace: x}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: r}
subjects: [{kind: ServiceAccount, name: s, namespace: x}]
---
apiVersion: plimsoll.dev/v1alpha1
kind: McpServer
metadata: {name: m, namespace: x}
spec: {serviceAccountName: s}
---
apiVersion: plimsoll.dev/v1alpha1
kind: Agent
metadata: {name: a, namespace: x}
spec:
  mcpServers: [{name: m}]
  intent:
    allow: [{apiGroups: [""], resources: ["*"], verbs: [get]}]
    deny: [{resources: [secrets], verbs: ["*"]}]
`)
	r := byName(t, runOn(t, p), "Agent/x/a")
	if len(r.Violations) != 1 || r.Violations[0].Kind != v1alpha1.ViolationDenied || r.Violations[0].Summary != "get secrets in x" {
		t.Fatalf("want one Denied 'get secrets in x', got %+v", r.Violations)
	}
}

func TestCovers(t *testing.T) {
	inX := []string{"x"}
	cases := []struct {
		name string
		rule v1alpha1.Rule
		at   atom
		want bool
	}{
		{"exact", v1alpha1.Rule{Verbs: []string{"get"}, Resources: []string{"pods"}, Namespaces: inX}, atom{verb: "get", resource: "pods", ns: "x"}, true},
		{"other namespace", v1alpha1.Rule{Verbs: []string{"get"}, Resources: []string{"pods"}, Namespaces: inX}, atom{verb: "get", resource: "pods", ns: "y"}, false},
		{"cluster-wide grant needs *", v1alpha1.Rule{Verbs: []string{"get"}, Resources: []string{"pods"}, Namespaces: inX}, atom{verb: "get", resource: "pods"}, false},
		{"star namespace", v1alpha1.Rule{Verbs: []string{"get"}, Resources: []string{"pods"}, Namespaces: []string{"*"}}, atom{verb: "get", resource: "pods"}, true},
		{"wildcard verb in grant", v1alpha1.Rule{Verbs: []string{"get", "list"}, Resources: []string{"pods"}, Namespaces: inX}, atom{verb: "*", resource: "pods", ns: "x"}, false},
		{"subresource wildcard", v1alpha1.Rule{Verbs: []string{"get"}, Resources: []string{"pods/*"}, Namespaces: inX}, atom{verb: "get", resource: "pods/log", ns: "x"}, true},
		{"group mismatch", v1alpha1.Rule{Verbs: []string{"get"}, APIGroups: []string{"apps"}, Resources: []string{"pods"}, Namespaces: inX}, atom{verb: "get", resource: "pods", ns: "x"}, false},
		{"named allow, unnamed grant", v1alpha1.Rule{Verbs: []string{"get"}, Resources: []string{"cm"}, ResourceNames: []string{"a"}, Namespaces: inX}, atom{verb: "get", resource: "cm", ns: "x"}, false},
		{"named allow, named grant", v1alpha1.Rule{Verbs: []string{"get"}, Resources: []string{"cm"}, ResourceNames: []string{"a", "b"}, Namespaces: inX}, atom{verb: "get", resource: "cm", ns: "x", names: []string{"a"}}, true},
		{"url prefix", v1alpha1.Rule{Verbs: []string{"get"}, NonResourceURLs: []string{"/metrics*"}}, atom{verb: "get", url: "/metrics/x"}, true},
	}
	for _, c := range cases {
		if got := covers(c.rule, c.at); got != c.want {
			t.Errorf("%s: covers = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestOverlaps(t *testing.T) {
	deny := v1alpha1.Rule{Verbs: []string{"*"}, Resources: []string{"secrets"}}
	for _, c := range []struct {
		at   atom
		want bool
	}{
		{atom{verb: "get", resource: "secrets", ns: "x"}, true},
		{atom{verb: "*", group: "*", resource: "*"}, true},
		{atom{verb: "get", resource: "configmaps", ns: "x"}, false},
		{atom{verb: "get", resource: "*/status", ns: "x"}, false},
	} {
		if got := overlaps(deny, c.at); got != c.want {
			t.Errorf("overlaps(%+v) = %v, want %v", c.at, got, c.want)
		}
	}
}

func TestDescribe(t *testing.T) {
	admin := model.PolicyRule{Verbs: []string{"*"}, APIGroups: []string{"*"}, Resources: []string{"*"}}
	if got := describe(admin, "", nil); !strings.HasPrefix(got, "cluster-admin") {
		t.Errorf("describe(admin) = %q", got)
	}
	if got := describe(admin, "x", nil); !strings.HasPrefix(got, "admin of namespace x") {
		t.Errorf("describe(ns admin) = %q", got)
	}
}

func TestDemoAWS(t *testing.T) {
	bad := byName(t, runOn(t, "../../examples/demo"), "Agent/payments/triage")
	var s3, iamWrite bool
	for _, v := range bad.Violations {
		if v.Target != v1alpha1.TargetAWS {
			continue
		}
		if strings.HasPrefix(v.Summary, "s3:* on ") &&
			strings.HasSuffix(v.Path, "⇒[create-workload in ops] ServiceAccount/ops/backup-runner ⇒[irsa] IAMRole/cluster-backups → RolePolicyAttachment/cluster-backups-rw → IAMPolicy/cluster-backups-rw") {
			s3 = true
		}
		if strings.HasPrefix(v.Summary, "IAM write through Crossplane") {
			iamWrite = true
		}
	}
	if !s3 || !iamWrite {
		t.Errorf("want the S3 path and the Crossplane IAM-write finding, got %+v", bad.Violations)
	}
}

const awsBase = `
apiVersion: v1
kind: ServiceAccount
metadata:
  name: s
  namespace: x
  annotations: {eks.amazonaws.com/role-arn: "arn:aws:iam::1:role/r"}
---
apiVersion: iam.aws.upbound.io/v1beta1
kind: Role
metadata: {name: r}
spec: {forProvider: {}}
---
apiVersion: iam.aws.upbound.io/v1beta1
kind: RolePolicy
metadata: {name: rp}
spec:
  forProvider:
    roleRef: {name: r}
    policy: '{"Statement": {"Effect": "Allow", "Action": ["s3:GetObject", "s3:DeleteObject"], "Resource": "arn:aws:s3:::b/*"}}'
---
apiVersion: plimsoll.dev/v1alpha1
kind: McpServer
metadata: {name: m, namespace: x}
spec: {serviceAccountName: s}
---
apiVersion: plimsoll.dev/v1alpha1
kind: Agent
metadata: {name: a, namespace: x}
spec:
  mcpServers: [{name: m}]
  intent:
`

func TestCloudIntent(t *testing.T) {
	for _, c := range []struct {
		name, intent string
		want         []string // Kind: Summary
	}{
		{"no cloud intent", `    allow: []`, []string{"Excess: s3:DeleteObject,s3:GetObject on arn:aws:s3:::b/*"}},
		{"allowed", `
    cloud:
      allow: [{actions: ["s3:*"], resources: ["arn:aws:s3:::b/*"]}]`, nil},
		{"partly allowed", `
    cloud:
      allow: [{actions: ["s3:Get*"], resources: ["arn:aws:s3:::b/*"]}]`, []string{"Excess: s3:DeleteObject on arn:aws:s3:::b/*"}},
		{"deny wins", `
    cloud:
      allow: [{actions: ["*"]}]
      deny: [{actions: ["s3:Delete*"]}]`, []string{"Denied: s3:DeleteObject on arn:aws:s3:::b/*"}},
		{"other bucket", `
    cloud:
      allow: [{actions: ["s3:*"], resources: ["arn:aws:s3:::c/*"]}]`, []string{"Excess: s3:DeleteObject,s3:GetObject on arn:aws:s3:::b/*"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := byName(t, runOn(t, write(t, awsBase+c.intent)), "Agent/x/a")
			var got []string
			for _, v := range r.Violations {
				got = append(got, string(v.Kind)+": "+v.Summary)
			}
			if strings.Join(got, "\n") != strings.Join(c.want, "\n") {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestMissingIRSARoleFailsClosed(t *testing.T) {
	in := strings.Replace(awsBase, "role/r", "role/elsewhere", 1) + "    allow: []\n"
	r := byName(t, runOn(t, write(t, in)), "Agent/x/a")
	if len(r.Violations) == 0 || r.Violations[0].Kind != v1alpha1.ViolationUnresolved || r.Violations[0].Target != v1alpha1.TargetAWS {
		t.Fatalf("want an AWS Unresolved violation first, got %+v", r.Violations)
	}
}
