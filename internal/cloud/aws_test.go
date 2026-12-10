package cloud

import (
	"slices"
	"testing"
)

func TestGlob(t *testing.T) {
	for _, c := range []struct {
		p, s string
		cs   bool
		want bool
	}{
		{"s3:*", "s3:GetObject", false, true},
		{"s3:*", "S3:GETOBJECT", false, true},
		{"s3:Get*", "s3:PutObject", false, false},
		{"s3:*", "s3:Get*", false, true}, // a wildcard is covered by a wider one
		{"s3:Get*", "s3:*", false, false},
		{"arn:aws:s3:::b/*", "arn:aws:s3:::b/x/y", true, true},
		{"arn:aws:s3:::b/*", "arn:aws:s3:::B/x", true, false},
		{"s3:Get?bject", "s3:GetObject", false, true},
	} {
		if got := glob(c.p, c.s, c.cs); got != c.want {
			t.Errorf("glob(%q, %q) = %v, want %v", c.p, c.s, got, c.want)
		}
	}
}

func TestOverlaps(t *testing.T) {
	for _, c := range []struct {
		p, q string
		want bool
	}{
		{"s3:Delete*", "s3:*", true},
		{"s3:Delete*", "s3:Get*", false},
		{"s3:DeleteObject", "s3:*", true},
		{"s3:DeleteObject", "s3:GetObject", false},
		{"*", "iam:PassRole", true},
	} {
		if got := Overlaps(c.p, c.q, false); got != c.want {
			t.Errorf("Overlaps(%q, %q) = %v, want %v", c.p, c.q, got, c.want)
		}
	}
}

func TestParsePolicy(t *testing.T) {
	stmts, err := parsePolicy(`{"Statement": [
		{"Effect": "Allow", "Action": "s3:GetObject", "Resource": "arn:aws:s3:::b/*"},
		{"Effect": "Deny", "Action": "*", "Resource": "*"},
		{"Effect": "Allow", "NotAction": "iam:*", "Resource": ["a", "b"]}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(stmts) != 2 {
		t.Fatalf("want the two Allow statements, got %+v", stmts)
	}
	if !slices.Equal(stmts[1].Actions, []string{"*"}) {
		t.Errorf("NotAction should count as *, got %v", stmts[1].Actions)
	}
	// Single statement object, written as YAML.
	stmts, err = parsePolicy(map[string]any{"Statement": map[string]any{"Effect": "Allow", "Action": []any{"sqs:*"}}})
	if err != nil || len(stmts) != 1 || !slices.Equal(stmts[0].Resources, []string{"*"}) {
		t.Fatalf("got %+v, %v", stmts, err)
	}
}

func role(name, trust string) map[string]any {
	fp := map[string]any{}
	if trust != "" {
		fp["assumeRolePolicy"] = trust
	}
	return map[string]any{"apiVersion": "iam.aws.upbound.io/v1beta1", "kind": "Role",
		"metadata": map[string]any{"name": name}, "spec": map[string]any{"forProvider": fp}}
}

const oidc = `"Principal": {"Federated": "arn:aws:iam::1:oidc-provider/x"}, "Action": "sts:AssumeRoleWithWebIdentity"`

func TestLinks(t *testing.T) {
	ix := NewIndex()
	ix.Add(role("by-annotation", ""), "t")
	ix.Add(role("by-trust", `{"Statement": {"Effect": "Allow", `+oidc+`,
		"Condition": {"StringLike": {"x:sub": "system:serviceaccount:apps:*"}}}}`), "t")
	ix.Add(role("open-trust", `{"Statement": {"Effect": "Allow", `+oidc+`}}`), "t")
	ix.Add(role("equals-is-literal", `{"Statement": {"Effect": "Allow", `+oidc+`,
		"Condition": {"StringEquals": {"x:sub": "system:serviceaccount:apps:*"}}}}`), "t")
	ix.Add(map[string]any{"apiVersion": "iam.aws.m.upbound.io/v1beta1", "kind": "Role",
		"metadata": map[string]any{"name": "pi", "namespace": "infra"}, "spec": map[string]any{"forProvider": map[string]any{}}}, "t")
	ix.Add(map[string]any{"apiVersion": "eks.aws.m.upbound.io/v1beta1", "kind": "PodIdentityAssociation",
		"metadata": map[string]any{"name": "web", "namespace": "infra"},
		"spec":     map[string]any{"forProvider": map[string]any{"namespace": "apps", "serviceAccount": "web", "roleArnRef": map[string]any{"name": "pi"}}}}, "t")
	ix.Resolve()

	var got []string
	for _, l := range ix.LinksFor("apps", "web", "arn:aws:iam::1:role/by-annotation") {
		got = append(got, l.Role.Ref+" via "+l.Via)
	}
	want := []string{
		"IAMRole/by-annotation via irsa",
		"IAMRole/infra/pi via pod-identity",
		"IAMRole/by-trust via trust-policy",
		"IAMRole/open-trust via trust-policy with no sub condition",
	}
	if !slices.Equal(got, want) {
		t.Errorf("links:\n got %q\nwant %q", got, want)
	}
	if !ix.MissingRole("arn:aws:iam::1:role/nope") || ix.MissingRole("arn:aws:iam::1:role/by-trust") {
		t.Error("MissingRole is wrong")
	}
}

func TestAttachments(t *testing.T) {
	ix := NewIndex()
	r := role("r", "")
	r["spec"].(map[string]any)["forProvider"].(map[string]any)["managedPolicyArns"] = []any{
		"arn:aws:iam::aws:policy/AmazonS3ReadOnlyAccess", "arn:aws:iam::aws:policy/SomethingElse"}
	ix.Add(r, "t")
	ix.Add(map[string]any{"apiVersion": "iam.aws.upbound.io/v1beta1", "kind": "Policy",
		"metadata": map[string]any{"name": "p"},
		"spec":     map[string]any{"forProvider": map[string]any{"policy": `{"Statement": {"Effect": "Allow", "Action": "sqs:SendMessage", "Resource": "*"}}`}}}, "t")
	ix.Add(map[string]any{"apiVersion": "iam.aws.upbound.io/v1beta1", "kind": "RolePolicyAttachment",
		"metadata": map[string]any{"name": "a"},
		"spec":     map[string]any{"forProvider": map[string]any{"role": "r", "policyArn": "arn:aws:iam::1:policy/p"}}}, "t")
	ix.Add(map[string]any{"apiVersion": "iam.aws.upbound.io/v1beta1", "kind": "RolePolicy",
		"metadata": map[string]any{"name": "inline"},
		"spec":     map[string]any{"forProvider": map[string]any{"roleRef": map[string]any{"name": "r"}, "policy": `{"Statement": {"Effect": "Allow", "Action": "kms:Decrypt", "Resource": "*"}}`}}}, "t")
	ix.Resolve()

	rr := ix.roles[0]
	var paths []string
	for _, g := range rr.Grants() {
		paths = append(paths, g.Path)
	}
	want := []string{
		"IAMRole/r.managedPolicyArns → arn:aws:iam::aws:policy/AmazonS3ReadOnlyAccess",
		"RolePolicyAttachment/a → IAMPolicy/p",
		"RolePolicy/inline",
	}
	if !slices.Equal(paths, want) {
		t.Errorf("grants:\n got %q\nwant %q", paths, want)
	}
	if len(rr.Unresolved) != 1 {
		t.Errorf("an unknown AWS-managed policy should be unresolved, got %q", rr.Unresolved)
	}
}
