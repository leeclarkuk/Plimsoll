// Package controller keeps every Agent's status in step with its reach,
// and serves the admission webhook that refuses Agents beyond their intent.
package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/leeclarkuk/Plimsoll/api/v1alpha1"
	"github.com/leeclarkuk/Plimsoll/internal/check"
	"github.com/leeclarkuk/Plimsoll/internal/load"
)

// MaxStatusViolations caps the violations written to an Agent's status.
const MaxStatusViolations = 20

// watched are the kinds whose changes can change an Agent's reach.
var watched = []schema.GroupVersionResource{
	load.AgentGVR,
	load.McpServerGVR,
	{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "roles"},
	{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "rolebindings"},
	{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"},
	{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings"},
	{Version: "v1", Resource: "serviceaccounts"},
	{Group: "apps", Version: "v1", Resource: "deployments"},
	{Group: "iam.aws.upbound.io", Version: "v1beta1", Resource: "roles"},
	{Group: "iam.aws.upbound.io", Version: "v1beta1", Resource: "rolepolicyattachments"},
	{Group: "iam.aws.upbound.io", Version: "v1beta1", Resource: "policies"},
}

// Controller recomputes reach on change and on a timer.
type Controller struct {
	Client dynamic.Interface
	Label  string
	Resync time.Duration
	Log    *slog.Logger

	// loadMu serialises full loads, which are the expensive part.
	loadMu sync.Mutex
}

// Run blocks until ctx ends.
func (c *Controller) Run(ctx context.Context) {
	trigger := make(chan struct{}, 1)
	poke := func() {
		select {
		case trigger <- struct{}{}:
		default:
		}
	}
	for _, gvr := range watched {
		go c.watch(ctx, gvr, poke)
	}
	tick := time.NewTicker(c.Resync)
	defer tick.Stop()
	poke()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-trigger:
			// Let a burst of changes (an Argo CD sync) settle.
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
		if err := c.reconcile(ctx); err != nil {
			c.Log.Error("reconcile", "err", err)
		}
	}
}

func (c *Controller) watch(ctx context.Context, gvr schema.GroupVersionResource, poke func()) {
	for ctx.Err() == nil {
		w, err := c.Client.Resource(gvr).Watch(ctx, metav1.ListOptions{})
		if err != nil {
			// The CRD may not be installed (yet); try again later.
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Minute):
			}
			continue
		}
		for range w.ResultChan() {
			poke()
		}
		w.Stop()
	}
}

// Load reads the cluster.
func (c *Controller) Load(ctx context.Context) (*load.Input, error) {
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	return load.Live(ctx, c.Client, c.Label)
}

func (c *Controller) reconcile(ctx context.Context) error {
	in, err := c.Load(ctx)
	if err != nil {
		return err
	}
	rep := check.Run(in)
	for i, a := range in.Agents {
		if err := c.writeStatus(ctx, a, rep.Agents[i]); err != nil {
			c.Log.Error("status", "agent", rep.Agents[i].Agent, "err", err)
		}
	}
	return nil
}

// StatusFor builds an Agent's status from its result, keeping the
// condition's transition time when its status has not changed.
func StatusFor(a v1alpha1.Agent, r check.Result, now time.Time) v1alpha1.AgentStatus {
	cond := v1alpha1.Condition{Type: v1alpha1.ConditionWithinIntent, Status: "True", Reason: "WithinIntent",
		Message: "acts as " + strings.Join(r.Identities, ", ")}
	if !r.WithinIntent {
		v := r.Violations[0]
		cond.Status, cond.Reason = "False", "ReachExceedsIntent"
		cond.Message = fmt.Sprintf("%d violation(s); worst: %s %s: %s via %s", len(r.Violations), v.Kind, v.Target, v.Summary, v.Path)
	}
	cond.LastTransitionTime = now.UTC().Format(time.RFC3339)
	for _, old := range a.Status.Conditions {
		if old.Type == cond.Type && old.Status == cond.Status && old.LastTransitionTime != "" {
			cond.LastTransitionTime = old.LastTransitionTime
		}
	}
	vs := r.Violations
	if len(vs) > MaxStatusViolations {
		vs = vs[:MaxStatusViolations]
	}
	return v1alpha1.AgentStatus{
		ObservedGeneration: a.Metadata.Generation,
		Conditions:         []v1alpha1.Condition{cond},
		Identities:         r.Identities,
		Violations:         vs,
	}
}

func (c *Controller) writeStatus(ctx context.Context, a v1alpha1.Agent, r check.Result) error {
	st := StatusFor(a, r, time.Now())
	if reflect.DeepEqual(normalise(st), normalise(a.Status)) {
		return nil
	}
	patch, err := json.Marshal(map[string]any{"status": st})
	if err != nil {
		return err
	}
	_, err = c.Client.Resource(load.AgentGVR).Namespace(a.Metadata.Namespace).
		Patch(ctx, a.Metadata.Name, types.MergePatchType, patch, metav1.PatchOptions{FieldManager: "plimsoll"}, "status")
	if err == nil {
		c.Log.Info("status", "agent", r.Agent, "withinIntent", r.WithinIntent, "violations", len(r.Violations))
	}
	return err
}

// normalise round-trips a status through JSON so nil and empty slices
// compare equal.
func normalise(s v1alpha1.AgentStatus) map[string]any {
	raw, _ := json.Marshal(s)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}
