package app

import (
	"encoding/json"
	"math"
	"testing"
)

func TestRunningHubRandomSeedFromJSONBounds(t *testing.T) {
	var fields []WorkflowField
	if err := json.Unmarshal([]byte(`[
		{"nodeId":"1","fieldName":"seed","fieldType":"INT","randomEnabled":true,"min":1000000,"max":1000000},
		{"nodeId":"2","fieldName":"noise_seed","fieldType":"INT","randomEnabled":true,"min":4294967295,"max":9007199254740991}
	]`), &fields); err != nil {
		t.Fatal(err)
	}
	input := canvasGenerationInput{Mode: "image", Config: providerConfig{InterfaceType: "runninghub-workflow-image"}}
	items, err := runningHubNodeInfo(fields, nil, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0]["fieldValue"] != "1000000" || items[1]["fieldValue"] != "4294967295" {
		t.Fatalf("unexpected seed values or missing uint32 cap: %#v", items)
	}
}

func TestWorkflowIntegerBound(t *testing.T) {
	for _, tc := range []struct {
		value any
		want  int64
	}{
		{nil, 7},
		{"   ", 7},
		{" 4294967295 ", 4294967295},
		{float64(4294967295), 4294967295},
		{json.Number("1000000"), 1000000},
		{int64(math.MaxInt64), math.MaxInt64},
	} {
		if value, err := workflowIntegerBound(tc.value, 7); err != nil || value != tc.want {
			t.Errorf("workflowIntegerBound(%#v) = %d, %v, want %d", tc.value, value, err, tc.want)
		}
	}
	for _, value := range []any{1.5, 1e20, math.NaN(), math.Inf(1), "1e3", true, uint64(math.MaxUint64)} {
		if _, err := workflowIntegerBound(value, 7); err == nil {
			t.Errorf("workflowIntegerBound(%#v) should reject invalid integer", value)
		}
	}
}
