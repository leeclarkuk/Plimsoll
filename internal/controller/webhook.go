package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/leeclarkuk/Plimsoll/api/v1alpha1"
	"github.com/leeclarkuk/Plimsoll/internal/check"
	"github.com/leeclarkuk/Plimsoll/internal/load"
)

// Loader reads the cluster's current state.
type Loader func(ctx context.Context) (*load.Input, error)

// Webhook validates Agents on create and update: the incoming Agent is
// checked against the cluster as it is now.
type Webhook struct {
	Load Loader
	// Shown is how many violations the denial message lists.
	Shown int
}

func (wh *Webhook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var review admissionv1.AdmissionReview
	if err := json.Unmarshal(body, &review); err != nil || review.Request == nil {
		http.Error(w, "not an AdmissionReview", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	resp := wh.Review(ctx, review.Request)
	resp.UID = review.Request.UID
	review.Response = resp
	review.Request = nil
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(review)
}

// Review decides one admission request.
func (wh *Webhook) Review(ctx context.Context, req *admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
	deny := func(code int32, msg string) *admissionv1.AdmissionResponse {
		return &admissionv1.AdmissionResponse{Result: &metav1.Status{Status: metav1.StatusFailure, Code: code, Reason: metav1.StatusReasonForbidden, Message: msg}}
	}
	if req.Kind.Kind != v1alpha1.KindAgent || (req.Operation != admissionv1.Create && req.Operation != admissionv1.Update) {
		return &admissionv1.AdmissionResponse{Allowed: true}
	}
	agent, err := load.DecodeAgent(req.Object.Raw)
	if err != nil {
		return deny(http.StatusBadRequest, "plimsoll: cannot read Agent: "+err.Error())
	}
	if agent.Metadata.Namespace == "" {
		agent.Metadata.Namespace = req.Namespace
	}
	in, err := wh.Load(ctx)
	if err != nil {
		// Fail closed: an Agent whose reach is unknown is not admitted.
		return deny(http.StatusInternalServerError, "plimsoll: cannot read the cluster to check this Agent: "+err.Error())
	}
	rep := check.Run(in.WithAgents(agent))
	res := rep.Agents[0]
	if res.WithinIntent {
		return &admissionv1.AdmissionResponse{Allowed: true}
	}
	return deny(http.StatusForbidden, DenyMessage(res, wh.Shown))
}

// DenyMessage explains a rejection, worst violation first.
func DenyMessage(r check.Result, shown int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s can reach more than its intent", r.Agent)
	if r.Intent != "" {
		fmt.Fprintf(&b, " (%q)", r.Intent)
	}
	b.WriteString(":")
	for i, v := range r.Violations {
		if shown > 0 && i == shown {
			fmt.Fprintf(&b, " … and %d more (see plimsoll check)", len(r.Violations)-shown)
			break
		}
		fmt.Fprintf(&b, " [%d] %s %s: %s via %s;", i+1, v.Kind, v.Target, v.Summary, v.Path)
	}
	return strings.TrimSuffix(b.String(), ";")
}
