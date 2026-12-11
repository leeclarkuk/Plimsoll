# Plimsoll

An Agent declares what it should be able to do. Plimsoll works out what it
can really reach, in Kubernetes and in AWS, from the manifests alone, and
fails if that goes further.

An AI agent in a cluster acts through MCP servers, and each MCP server
runs as a Kubernetes service account. Whatever that account can do, or
can become, the agent can do too, and through IRSA that reaches AWS.
Plimsoll adds two resources: an `Agent`, which says in plain rules what
the agent is meant to do, and an `McpServer`, which says what it runs as.
It checks one against the other from the command line, in CI, or in the
cluster as an admission webhook that Argo CD reports on.

![Argo CD: the triage Agent's sync is refused with the path to cluster-admin; triage-safe syncs, then turns Degraded when a RoleBinding is added later](docs/argocd-demo.gif)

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

## In the cluster: controller, webhook and Argo CD

`plimsoll controller` runs in the cluster ([deploy/plimsoll.yaml](deploy/plimsoll.yaml))
and does two jobs:

- **Admission webhook.** On create or update, the Agent is checked against
  the cluster as it is at that moment. An Agent beyond its intent is
  refused, and the refusal lists the paths. Argo CD shows it as the sync
  error:

  ```
  one or more objects failed to apply, reason: admission webhook "agents.plimsoll.dev" denied the request:
  Agent/payments/triage can reach more than its intent ("reads pods in payments, restarts deployments, never touches secrets"):
  [1] Denied kubernetes: cluster-admin (every verb on every resource, cluster-wide) via … ⇒[create-workload in argocd] ServiceAccount/argocd/argocd-application-controller → …
  [2] Denied kubernetes: cluster-admin (every verb on every resource, cluster-wide) via … ⇒[create-workload in ops] ServiceAccount/ops/backup-runner → …
  [3] Excess aws: IAM write through Crossplane …  … and 2 more
  ```

  The webhook fails closed. If Plimsoll can't read the cluster, the Agent
  is refused.
- **Status controller.** It re-checks every Agent when RBAC, workloads,
  McpServers or Crossplane IAM objects change, and every 30 seconds. It
  writes the result to `status` (`kubectl get agents` shows a
  `WITHIN-INTENT` column). This catches drift the webhook never sees, such
  as a RoleBinding added next week. With
  [deploy/argocd-health.yaml](deploy/argocd-health.yaml) merged into
  `argocd-cm`, Argo CD shows such an Agent as Degraded, with the worst path
  as its message.

In the cluster, Plimsoll has read-only access, plus `patch` on
`agents/status`. It cannot read Secrets.

In Argo CD, put Agents in a later sync wave than their McpServers and
RBAC, so the webhook checks them against what they depend on. The demo
uses `argocd.argoproj.io/sync-wave: "1"`.

### The full demo on kind

```sh
make argocd-demo
```

This builds the images and deploys Plimsoll with a throwaway webhook
certificate. It then installs Argo CD and a small in-cluster git server
(so no public repository is needed), and creates three applications:
`platform`, `triage-safe` (syncs and is Healthy) and `triage` (sync
refused).

On a live cluster, `triage` can also reach cluster-admin through Argo CD
itself: creating pods in the `argocd` namespace lets it run as the
application controller. Plimsoll reports both routes.

## Usage

```
plimsoll check -f <file|dir> [-f ...] [-n namespace] [-o text|json] [--max N]
plimsoll controller [--in-cluster | --kubeconfig F --context C] [--resync 30s] [--webhook-addr :9443] [--cert-dir /certs]
plimsoll version
```

`check` reads manifests and reports each Agent. `-n` is the namespace for
objects that have none (`default`), and `--max` limits the violations
shown per Agent in text output (5; `0` for all). `controller` runs the
webhook and status controller described above.

## Install

Each [release](https://github.com/leeclarkuk/Plimsoll/releases) has
`plimsoll` for Linux, macOS and Windows, with checksums, and an image for
the controller, `ghcr.io/leeclarkuk/plimsoll:VERSION` (the version without
its `v`, such as `0.1.0`). To run a release in a cluster, set that image
in [deploy/plimsoll.yaml](deploy/plimsoll.yaml), which uses a local build.
Or build from source:

```sh
go install github.com/leeclarkuk/Plimsoll/cmd/plimsoll@latest
```

## Build

```sh
make build test lint
make demo            # exits 2: one agent passes, one fails
make kind-validate   # validates the CRDs and the whole demo, AWS objects included, on kind
make e2e             # runs Plimsoll on kind and applies the demo: triage is refused
```

Releases are made by pushing a tag: see [docs/releasing.md](docs/releasing.md).

Plimsoll uses the engine from [Lift](https://github.com/leeclarkuk/Lift) v0.2.0.

## Roadmap

1. A GitHub Action for pull requests.
2. A Helm chart, with cert-manager for the webhook certificate.
3. Role chaining and IAM self-escalation (`iam:PassRole`,
   `iam:CreatePolicyVersion`, and similar) in AWS.

## Licence

[Apache 2.0](LICENSE)
