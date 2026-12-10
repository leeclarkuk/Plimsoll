package load

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/leeclarkuk/Lift/pkg/ingest"
)

// GVRs Plimsoll reads from a live cluster, beyond Lift's RBAC and workloads.
var (
	AgentGVR     = schema.GroupVersionResource{Group: "plimsoll.dev", Version: "v1alpha1", Resource: "agents"}
	McpServerGVR = schema.GroupVersionResource{Group: "plimsoll.dev", Version: "v1alpha1", Resource: "mcpservers"}

	liveExtra = []schema.GroupVersionResource{
		AgentGVR,
		McpServerGVR,
		{Version: "v1", Resource: "serviceaccounts"}, // for IRSA annotations
		{Group: "iam.aws.upbound.io", Version: "v1beta1", Resource: "roles"},
		{Group: "iam.aws.upbound.io", Version: "v1beta1", Resource: "policies"},
		{Group: "iam.aws.upbound.io", Version: "v1beta1", Resource: "rolepolicyattachments"},
		{Group: "iam.aws.upbound.io", Version: "v1beta1", Resource: "rolepolicies"},
		{Group: "iam.aws.m.upbound.io", Version: "v1beta1", Resource: "roles"},
		{Group: "iam.aws.m.upbound.io", Version: "v1beta1", Resource: "policies"},
		{Group: "iam.aws.m.upbound.io", Version: "v1beta1", Resource: "rolepolicyattachments"},
		{Group: "iam.aws.m.upbound.io", Version: "v1beta1", Resource: "rolepolicies"},
		{Group: "eks.aws.upbound.io", Version: "v1beta1", Resource: "podidentityassociations"},
		{Group: "eks.aws.m.upbound.io", Version: "v1beta1", Resource: "podidentityassociations"},
	}
)

// Live reads everything Plimsoll needs from a cluster. Kinds whose CRD is
// not installed are skipped; kinds Plimsoll may not list are warnings.
func Live(ctx context.Context, client dynamic.Interface, label string) (*Input, error) {
	b := ingest.NewBuilder(ingest.Options{Cluster: label})
	if err := b.AddLive(ctx, client, label); err != nil {
		return nil, err
	}
	in := newInput(false)
	for _, gvr := range liveExtra {
		list, err := client.Resource(gvr).List(ctx, metav1.ListOptions{})
		switch {
		case apierrors.IsNotFound(err):
			if gvr == AgentGVR || gvr == McpServerGVR {
				return nil, fmt.Errorf("list %s: %w (are Plimsoll's CRDs installed?)", gvr.Resource, err)
			}
			continue
		case apierrors.IsForbidden(err):
			in.Warnings = append(in.Warnings, fmt.Sprintf("cannot list %s: reach through them is not counted", gvr.GroupResource()))
			continue
		case err != nil:
			return nil, fmt.Errorf("list %s: %w", gvr.GroupResource(), err)
		}
		for _, item := range list.Items {
			if err := in.addObject(item.Object, "live "+gvr.GroupResource().String(), "default"); err != nil {
				return nil, err
			}
		}
	}
	in.finish(b)
	return in, nil
}
