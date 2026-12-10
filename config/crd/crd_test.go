package crd

import (
	"os"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/leeclarkuk/Plimsoll/api/v1alpha1"
)

// The CRDs are hand-written; keep them in step with the Go types.
func TestCRDs(t *testing.T) {
	for file, kind := range map[string]string{
		"plimsoll.dev_agents.yaml":     v1alpha1.KindAgent,
		"plimsoll.dev_mcpservers.yaml": v1alpha1.KindMcpServer,
	} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var crd struct {
			Spec struct {
				Group string `json:"group"`
				Names struct {
					Kind string `json:"kind"`
				} `json:"names"`
				Versions []struct {
					Name   string `json:"name"`
					Schema struct {
						OpenAPIV3Schema map[string]any `json:"openAPIV3Schema"`
					} `json:"schema"`
				} `json:"versions"`
			} `json:"spec"`
		}
		if err := yaml.Unmarshal(raw, &crd); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if crd.Spec.Group != v1alpha1.Group || crd.Spec.Names.Kind != kind ||
			len(crd.Spec.Versions) != 1 || crd.Spec.Versions[0].Name != v1alpha1.Version ||
			crd.Spec.Versions[0].Schema.OpenAPIV3Schema == nil {
			t.Errorf("%s: unexpected group/kind/version/schema: %+v", file, crd.Spec)
		}
	}
}

// TestIntentSchema guards the nested rule schema, which is easy to
// mis-indent by hand.
func TestIntentSchema(t *testing.T) {
	raw, err := os.ReadFile("plimsoll.dev_agents.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	dig := func(m any, keys ...string) any {
		for _, k := range keys {
			mm, ok := m.(map[string]any)
			if !ok {
				return nil
			}
			m = mm[k]
		}
		return m
	}
	versions, _ := dig(doc, "spec", "versions").([]any)
	if len(versions) != 1 {
		t.Fatal("want one version")
	}
	intent := dig(versions[0], "schema", "openAPIV3Schema", "properties", "spec", "properties", "intent", "properties")
	for _, list := range []string{"allow", "deny"} {
		if dig(intent, list, "items", "properties", "verbs", "type") != "array" {
			t.Errorf("intent.%s.items.properties.verbs is not an array schema", list)
		}
		if dig(intent, "cloud", "properties", list, "items", "properties", "actions", "type") != "array" {
			t.Errorf("intent.cloud.%s.items.properties.actions is not an array schema", list)
		}
	}
}
