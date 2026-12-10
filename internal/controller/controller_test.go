package controller

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/leeclarkuk/Plimsoll/api/v1alpha1"
	"github.com/leeclarkuk/Plimsoll/internal/check"
	"github.com/leeclarkuk/Plimsoll/internal/load"
)

func demo(t *testing.T) *load.Input {
	t.Helper()
	in, err := load.Files([]string{"../../examples/demo"}, "default")
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func agentNamed(t *testing.T, in *load.Input, name string) v1alpha1.Agent {
	t.Helper()
	for _, a := range in.Agents {
		if a.Metadata.Name == name {
			return a
		}
	}
	t.Fatalf("no agent %s", name)
	return v1alpha1.Agent{}
}

func review(t *testing.T, wh *Webhook, a v1alpha1.Agent) *admissionv1.AdmissionResponse {
	t.Helper()
	a.Metadata.Namespace = "" // as on create, from the request
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return wh.Review(context.Background(), &admissionv1.AdmissionRequest{
		Kind:      metaKind(v1alpha1.KindAgent),
		Namespace: "payments",
		Operation: admissionv1.Create,
		Object:    runtime.RawExtension{Raw: raw},
	})
}

func TestWebhook(t *testing.T) {
	in := demo(t)
	wh := &Webhook{Load: func(context.Context) (*load.Input, error) { return in, nil }, Shown: 2}

	if resp := review(t, wh, agentNamed(t, in, "triage-safe")); !resp.Allowed {
		t.Fatalf("triage-safe should be admitted: %+v", resp.Result)
	}
	resp := review(t, wh, agentNamed(t, in, "triage"))
	if resp.Allowed {
		t.Fatal("triage should be refused")
	}
	msg := resp.Result.Message
	for _, want := range []string{"Agent/payments/triage can reach more than its intent", "[1] Denied kubernetes: cluster-admin", "ClusterRole/cluster-admin", "… and"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}

	failing := &Webhook{Load: func(context.Context) (*load.Input, error) { return nil, errors.New("boom") }}
	if resp := review(t, failing, agentNamed(t, in, "triage-safe")); resp.Allowed {
		t.Error("an Agent must not be admitted when the cluster cannot be read")
	}
}

func TestStatusFor(t *testing.T) {
	in := demo(t)
	rep := check.Run(in)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, a := range in.Agents {
		st := StatusFor(a, rep.Agents[i], t0)
		c := st.Conditions[0]
		want := "True"
		if a.Metadata.Name == "triage" {
			want = "False"
		}
		if c.Type != v1alpha1.ConditionWithinIntent || c.Status != want {
			t.Errorf("%s: condition %+v, want status %s", a.Metadata.Name, c, want)
		}
		// Unchanged status keeps its transition time.
		a.Status = st
		if again := StatusFor(a, rep.Agents[i], t0.Add(time.Hour)); again.Conditions[0].LastTransitionTime != c.LastTransitionTime {
			t.Errorf("%s: transition time moved without a transition", a.Metadata.Name)
		}
	}
}

func metaKind(kind string) metav1.GroupVersionKind {
	return metav1.GroupVersionKind{Group: v1alpha1.Group, Version: v1alpha1.Version, Kind: kind}
}
