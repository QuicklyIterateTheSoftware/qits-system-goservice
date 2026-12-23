package targets_test

import (
	"encoding/json"

	"qits.wohlben.eu/qits-system-goservice/internal/runner"
	"qits.wohlben.eu/qits-system-goservice/internal/targets"
)

// object reads what an answer has as any JSON.
func object(raw json.RawMessage) map[string]any {
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}

func memoryLimit(v targets.LeaseView) any {
	limits, _ := object(json.RawMessage(v.Spec))["limits"].(map[string]any)
	return limits["memory"]
}

// pinOf is the pin a target's answer shows.
func pinOf(v targets.TargetView) runner.Pin {
	return runner.Pin{Version: v.RunnerPin.Version, Image: v.RunnerPin.Image, Source: v.RunnerPin.Source.String()}
}
