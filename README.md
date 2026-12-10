# Plimsoll

An Agent declares what it should be able to do. Plimsoll works out what it
can really reach, in Kubernetes and in AWS, from the manifests alone, and
fails if that goes further.

```
$ plimsoll check -f examples/demo
✗ Agent/payments/triage exceeds its intent "reads pods in payments, restarts deployments, never touches secrets": 4 violation(s)
  Denied     k8s can reach cluster-admin (every verb on every resource, cluster-wide)
                 via Agent/payments/triage → McpServer/mcp-tools/kubectl → ServiceAccount/mcp-tools/ops-tools → ⇒[create-workload in ops] ServiceAccount/ops/backup-runner → ClusterRoleBinding/backup-runner-admin → ClusterRole/cluster-admin
  Excess     AWS can reach IAM write through Crossplane (create roles.iam.aws.upbound.io): can grant itself anything the provider's credentials can
                 via Agent/payments/triage → McpServer/mcp-tools/kubectl → ServiceAccount/mcp-tools/ops-tools → ⇒[create-workload in ops] ServiceAccount/ops/backup-runner → ClusterRoleBinding/backup-runner-admin → ClusterRole/cluster-admin
  Excess     AWS can reach s3:* on arn:aws:s3:::acme-cluster-backups,arn:aws:s3:::acme-cluster-backups/*
                 via Agent/payments/triage → McpServer/mcp-tools/kubectl → ServiceAccount/mcp-tools/ops-tools → ⇒[create-workload in ops] ServiceAccount/ops/backup-runner ⇒[irsa] IAMRole/cluster-backups → RolePolicyAttachment/cluster-backups-rw → IAMPolicy/cluster-backups-rw
  Excess     k8s can reach create pods cluster-wide
                 via Agent/payments/triage → McpServer/mcp-tools/kubectl → ServiceAccount/mcp-tools/ops-tools → ClusterRoleBinding/ops-tools-debug → ClusterRole/kubectl-debug
✓ Agent/payments/triage-safe is within its intent (acts as ServiceAccount/mcp-tools/k8s-readonly)
```

Both agents have the same instructions and the same intent. The only
difference is the MCP server they are bound to. The kubectl server can
create pods, so it can run a pod as `ops/backup-runner`: that account is
cluster-admin, and its IRSA role, which Crossplane provisions, can do
anything to the backup bucket.

## How it works

Plimsoll follows each Agent through:

1. the `McpServer`s it is bound to;
2. the ServiceAccount each server runs as (named directly, or read from the
   server's Deployment);
3. that account's effective Kubernetes access, using
   [Lift](https://github.com/leeclarkuk/Lift)'s engine, which follows
   escalation: creating pods or writing pod controllers, `bind`/`escalate`,
   impersonation, token requests and more;
4. the AWS IAM roles of that account and of every account it can become,
   read from Crossplane's managed resources (`iam.aws.upbound.io` Role,
   Policy, RolePolicyAttachment, RolePolicy and the namespaced
   `iam.aws.m.upbound.io` versions). An account is linked to a role by its
   `eks.amazonaws.com/role-arn` annotation (IRSA), by a role trust policy
   whose web-identity `sub` condition matches it, or by an EKS
   `PodIdentityAssociation`.

Plimsoll also reports Kubernetes access that can create or change
Crossplane's IAM objects. Crossplane applies them with its own AWS
credentials, so that access lets an agent grant itself AWS permissions.

Every grant is then compared with the Agent's intent. A grant that no
`allow` rule covers is **Excess**. A grant that matches a `deny` rule is
**Denied**, even if an allow rule covers it. A reference Plimsoll can't
follow (a missing McpServer or workload) is **Unresolved**, and the check
fails closed.

## The API

```yaml
apiVersion: plimsoll.dev/v1alpha1
kind: Agent
metadata: {name: triage, namespace: payments}
spec:
  mcpServers:
    - {name: kubectl, namespace: mcp-tools}
  intent:
    description: reads pods in payments, restarts deployments, never touches secrets
    allow:                    # namespaces default to the Agent's own
      - {apiGroups: [""], resources: [pods, pods/log], verbs: [get, list, watch]}
      - {apiGroups: [apps], resources: [deployments], verbs: [get, patch]}
    deny:                     # namespaces default to everywhere
      - {resources: [secrets], verbs: ["*"]}
    cloud:                    # with no cloud allow rules, any AWS reach is a violation
      allow:
        - {actions: ["s3:GetObject"], resources: ["arn:aws:s3:::payments-reports/*"]}
      deny:
        - {actions: ["s3:Delete*", "iam:*"]}
---
apiVersion: plimsoll.dev/v1alpha1
kind: McpServer
metadata: {name: kubectl, namespace: mcp-tools}
spec:
  url: http://kubectl-mcp.mcp-tools.svc:8080/mcp
  workloadRef: {kind: Deployment, name: kubectl-mcp}   # or serviceAccountName
```

CRDs are in [config/crd](config/crd). Exit codes: 0 within intent,
2 any Agent exceeds its intent, 1 error.

## What a result means

- **The result is an upper bound for the whole server.** All of an MCP server's tools run as one
  identity, so an Agent's reach is everything that identity can do, not what
  any one tool happens to call. For blast radius, that is the number that
  matters.
- **"Restart deployments" is not a safe permission.** `patch deployments`
  can change the pod template's `serviceAccountName`, so it lets an agent run
  as any account in that namespace. Plimsoll reports this. Keep powerful
  accounts out of namespaces where agents can write workloads.
- **Admission policies are not modelled yet.** A ValidatingAdmissionPolicy
  that blocks service-account changes is not taken into account.
- **AWS reach is also an upper bound.** Deny statements, conditions,
  permission boundaries and SCPs are not subtracted, and `NotAction` or
  `NotResource` counts as `*`. Role chaining (`sts:AssumeRole` from one role
  to another) is not followed yet. Of the AWS-managed policies, only
  AdministratorAccess, AmazonS3FullAccess and AmazonS3ReadOnlyAccess are
  known. Any other managed policy, and any IRSA role that is not in the
  manifests, is Unresolved, so the check fails rather than guesses.

## Build

```sh
make build test lint
make demo            # exits 2: one agent passes, one fails
make kind-validate   # validates the CRDs and the whole demo, AWS objects included, on kind
```

Until Lift's `pkg/` move is released, `go.mod` builds against `../Lift`.

## Roadmap

1. A controller that writes `status`, a validating webhook that rejects
   Agents beyond their intent, and an Argo CD health check.
2. A GitHub Action for pull requests.
3. Role chaining and IAM self-escalation (`iam:PassRole`,
   `iam:CreatePolicyVersion`, and similar) in AWS.
