package nullplatform

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
)

func actionSpecState(extra map[string]string) *terraform.InstanceState {
	attrs := map[string]string{
		"id": "as-1", "name": "verb", "type": "custom",
		"service_specification_id": "spec-1",
		"parameters":               `{"schema":{}}`,
		"results":                  `{"schema":{}}`,
		"last_snapshot_id":         "snap-1",
		"retryable":                "false",
		"parallelize":              "false",
	}
	for k, v := range extra {
		attrs[k] = v
	}
	return &terraform.InstanceState{ID: "as-1", Attributes: attrs}
}

func actionSpecConfig(extra map[string]any) *terraform.ResourceConfig {
	cfg := map[string]any{
		"name": "verb", "type": "custom", "service_specification_id": "spec-1",
		"parameters": `{"schema":{}}`, "results": `{"schema":{}}`,
	}
	for k, v := range extra {
		cfg[k] = v
	}
	return terraform.NewResourceConfigRaw(cfg)
}

// A content change mints a new snapshot: the plan marks last_snapshot_id as
// known after apply, so a resource that pins it plans the new value.
func TestActionSpecificationPlan_ContentChangeRecomputesLastSnapshotID(t *testing.T) {
	diff, err := resourceActionSpecification().Diff(context.Background(), actionSpecState(nil),
		actionSpecConfig(map[string]any{"parameters": `{"schema":{"type":"object"}}`}), nil)
	if err != nil {
		t.Fatalf("computing the diff: %v", err)
	}
	if diff == nil || diff.Attributes["last_snapshot_id"] == nil || !diff.Attributes["last_snapshot_id"].NewComputed {
		t.Fatalf("last_snapshot_id should be known after apply, got diff %v", diff)
	}
}

// An unchanged action specification plans nothing, last_snapshot_id included.
func TestActionSpecificationPlan_NoChangeKeepsLastSnapshotID(t *testing.T) {
	diff, err := resourceActionSpecification().Diff(context.Background(), actionSpecState(nil), actionSpecConfig(nil), nil)
	if err != nil {
		t.Fatalf("computing the diff: %v", err)
	}
	if diff != nil && len(diff.Attributes) > 0 {
		t.Fatalf("expected no diff, got %v", diff.Attributes)
	}
}

// The API has no description for an action specification and answers {} for
// annotations never set: neither shows as a difference.
func TestActionSpecificationPlan_UnstoredDescriptionAndEmptyAnnotationsPlanNothing(t *testing.T) {
	diff, err := resourceActionSpecification().Diff(context.Background(),
		actionSpecState(map[string]string{"description": "", "annotations": "{}"}),
		actionSpecConfig(map[string]any{"description": "what it does"}), nil)
	if err != nil {
		t.Fatalf("computing the diff: %v", err)
	}
	if diff != nil && len(diff.Attributes) > 0 {
		t.Fatalf("expected no diff, got %v", diff.Attributes)
	}
}

// Annotations that really change still plan, and mint a new snapshot.
func TestActionSpecificationPlan_ChangedAnnotationsStillPlan(t *testing.T) {
	diff, err := resourceActionSpecification().Diff(context.Background(),
		actionSpecState(map[string]string{"annotations": "{}"}),
		actionSpecConfig(map[string]any{"annotations": `{"team":"payments"}`}), nil)
	if err != nil {
		t.Fatalf("computing the diff: %v", err)
	}
	if diff == nil || diff.Attributes["annotations"] == nil {
		t.Fatalf("annotations should plan a change, got %v", diff)
	}
	if !diff.Attributes["last_snapshot_id"].NewComputed {
		t.Errorf("last_snapshot_id should be known after apply")
	}
}

// A new action specification plans its create; last_snapshot_id comes after
// apply as for any computed attribute, and the snapshot rule stays out of it.
func TestActionSpecificationPlan_CreatePlansWithoutError(t *testing.T) {
	diff, err := resourceActionSpecification().Diff(context.Background(), nil, actionSpecConfig(nil), nil)
	if err != nil {
		t.Fatalf("computing the diff: %v", err)
	}
	if diff == nil || diff.Attributes["last_snapshot_id"] == nil || !diff.Attributes["last_snapshot_id"].NewComputed {
		t.Fatalf("a new action specification should plan last_snapshot_id as known after apply, got %v", diff)
	}
}
