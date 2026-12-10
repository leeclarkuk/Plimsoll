// Package v1alpha1 holds Plimsoll's API types: Agent and McpServer.
//
// An Agent declares an intent: what it should be able to do. Plimsoll
// traces the Agent through the MCP servers it is bound to, the
// ServiceAccount each server runs as, and that account's effective
// Kubernetes access (escalation included). Anything the Agent can reach
// that its intent does not allow is a violation.
package v1alpha1

// Group and Version of Plimsoll's API.
const (
	Group      = "plimsoll.dev"
	Version    = "v1alpha1"
	APIVersion = Group + "/" + Version

	KindAgent     = "Agent"
	KindMcpServer = "McpServer"
)

// ObjectMeta is the subset of metav1.ObjectMeta Plimsoll reads.
type ObjectMeta struct {
	Name        string            `json:"name"`
	Generation  int64             `json:"generation,omitempty"`
	Namespace   string            `json:"namespace,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

// Agent is an AI agent and the intent it is held to.
type Agent struct {
	APIVersion string      `json:"apiVersion"`
	Kind       string      `json:"kind"`
	Metadata   ObjectMeta  `json:"metadata"`
	Spec       AgentSpec   `json:"spec"`
	Status     AgentStatus `json:"status,omitempty"`
}

// AgentSpec describes the agent, its tools and its intent.
type AgentSpec struct {
	// Model and Instructions describe the agent; Plimsoll does not read them.
	Model        string `json:"model,omitempty"`
	Instructions string `json:"instructions,omitempty"`
	// ServiceAccountName is the agent's own pod identity, if it runs in the
	// cluster. Its access counts towards the agent's reach.
	ServiceAccountName string `json:"serviceAccountName,omitempty"`
	// McpServers are the MCP servers whose tools the agent may call.
	McpServers []McpServerRef `json:"mcpServers,omitempty"`
	// Intent is what the agent is meant to be able to do.
	Intent Intent `json:"intent"`
}

// McpServerRef points at an McpServer. Namespace defaults to the Agent's.
type McpServerRef struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
}

// Intent bounds an agent's reach. Everything not allowed is a violation;
// anything matching Deny is a violation even when Allow covers it.
type Intent struct {
	// Description is the intent in plain words, shown in reports.
	Description string `json:"description,omitempty"`
	Allow       []Rule `json:"allow,omitempty"`
	Deny        []Rule `json:"deny,omitempty"`
	// Cloud bounds what the agent may do in AWS. With no cloud allow
	// rules, any AWS reach is a violation.
	Cloud CloudIntent `json:"cloud,omitempty"`
}

// CloudIntent bounds an agent's AWS reach.
type CloudIntent struct {
	Allow []CloudRule `json:"allow,omitempty"`
	Deny  []CloudRule `json:"deny,omitempty"`
}

// CloudRule matches IAM actions on resources, with IAM's * and ? wildcards.
// Actions match case-insensitively; resources (ARNs) case-sensitively.
type CloudRule struct {
	Actions   []string `json:"actions"`
	Resources []string `json:"resources,omitempty"` // empty means "*"
}

// Rule is an RBAC-style rule with a namespace scope.
type Rule struct {
	Verbs         []string `json:"verbs"`
	APIGroups     []string `json:"apiGroups,omitempty"`
	Resources     []string `json:"resources,omitempty"`
	ResourceNames []string `json:"resourceNames,omitempty"`
	// Namespaces the rule applies in. "*" means every namespace and
	// cluster-scoped resources. For allow rules, empty means the Agent's
	// own namespace; for deny rules, empty means everywhere.
	Namespaces      []string `json:"namespaces,omitempty"`
	NonResourceURLs []string `json:"nonResourceURLs,omitempty"`
}

// AgentStatus is written by the controller.
type AgentStatus struct {
	ObservedGeneration int64       `json:"observedGeneration,omitempty"`
	Conditions         []Condition `json:"conditions,omitempty"`
	// Identities are the Kubernetes identities the agent acts through.
	Identities []string    `json:"identities,omitempty"`
	Violations []Violation `json:"violations,omitempty"`
}

// Condition mirrors metav1.Condition.
type Condition struct {
	Type               string `json:"type"`
	Status             string `json:"status"`
	Reason             string `json:"reason,omitempty"`
	Message            string `json:"message,omitempty"`
	LastTransitionTime string `json:"lastTransitionTime,omitempty"`
}

// ConditionWithinIntent is True when the agent's reach fits its intent.
const ConditionWithinIntent = "WithinIntent"

// Violation targets.
const (
	TargetKubernetes = "kubernetes"
	TargetAWS        = "aws"
)

// ViolationKind says why reach broke the intent.
type ViolationKind string

const (
	// ViolationExcess is reach no allow rule covers.
	ViolationExcess ViolationKind = "Excess"
	// ViolationDenied is reach that matches a deny rule.
	ViolationDenied ViolationKind = "Denied"
	// ViolationUnresolved is a reference Plimsoll could not follow, so
	// reach is unknown and the check fails closed.
	ViolationUnresolved ViolationKind = "Unresolved"
)

// Violation is one way the agent exceeds its intent, with the path that
// proves it.
type Violation struct {
	Kind ViolationKind `json:"kind"`
	// Target is where the reach lands: kubernetes or aws.
	Target string `json:"target"`
	// Summary is a short, human description, e.g. "cluster-admin".
	Summary string `json:"summary"`
	// Path runs from the Agent to the permission.
	Path string `json:"path"`
	// Escalated is true when the path needs an escalation technique.
	Escalated bool `json:"escalated,omitempty"`
}

// McpServer is an MCP server whose tools agents can call.
type McpServer struct {
	APIVersion string        `json:"apiVersion"`
	Kind       string        `json:"kind"`
	Metadata   ObjectMeta    `json:"metadata"`
	Spec       McpServerSpec `json:"spec"`
}

// McpServerSpec says where the server runs and as whom. Set exactly one of
// ServiceAccountName or WorkloadRef.
type McpServerSpec struct {
	URL string `json:"url,omitempty"`
	// Tools lists the tool names the server exposes. Informational: all of
	// a server's tools run with the same identity.
	Tools []string `json:"tools,omitempty"`
	// ServiceAccountName is the identity the server's tools run as.
	ServiceAccountName string `json:"serviceAccountName,omitempty"`
	// WorkloadRef names the Deployment (or other workload) running the
	// server, in the server's namespace; its service account is used.
	WorkloadRef *WorkloadRef `json:"workloadRef,omitempty"`
}

// WorkloadRef names a workload in the McpServer's namespace.
type WorkloadRef struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}
