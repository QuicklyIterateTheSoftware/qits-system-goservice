package config

import (
	"strings"
	"testing"
)

// The defaults name only released slot images (qits-4309): the Go port defaulted the workspace
// image to qits/qits-workspace, which nothing releases. The login probe has no default image
// (qits-4813): no version is released on every platform. A configured version is taken.
func TestTheDefaultSlotImagesAreReleased(t *testing.T) {
	t.Setenv("QITS_DOMAIN", "example.test")
	t.Setenv("QITS_SYSTEM_TARGETS_WORKSPACE_IMAGE", "")
	t.Setenv("QITS_SYSTEM_TARGETS_SLOT_IMAGES", "")
	t.Setenv("QITS_SYSTEM_TARGETS_RUNNER_REGISTRY", "")
	t.Setenv("QITS_SYSTEM_TARGETS_WORKSPACE_IMAGE_VERSION", "")
	cfg := FromEnv()
	if err := cfg.ValidateSlotImages(); err != nil {
		t.Fatalf("the defaults are refused: %v", err)
	}
	if cfg.Targets.WorkspaceImage != "qits/workspace" {
		t.Errorf("WorkspaceImage = %q, want qits/workspace", cfg.Targets.WorkspaceImage)
	}
	if cfg.Targets.ProbeImageFallback != "" {
		t.Errorf("ProbeImageFallback = %q, want none", cfg.Targets.ProbeImageFallback)
	}
	t.Setenv("QITS_SYSTEM_TARGETS_WORKSPACE_IMAGE_VERSION", "2026.1223.2456")
	if got, want := FromEnv().Targets.ProbeImageFallback, "registry.qits.example.test/qits/workspace:2026.1223.2456"; got != want {
		t.Errorf("ProbeImageFallback = %q, want %q", got, want)
	}
}

func TestAReleasedConfigurationPasses(t *testing.T) {
	for _, c := range []struct{ workspace, slots string }{
		{"qits/workspace", "qits/"},
		{"registry.qits.example.test/qits/workspace", "registry.qits.example.test/qits/workspace,registry.qits.example.test/qits/build-images"},
		{"/qits/workspace", "qits/build-images/release-tools, qits/workspace"},
	} {
		t.Setenv("QITS_SYSTEM_TARGETS_WORKSPACE_IMAGE", c.workspace)
		t.Setenv("QITS_SYSTEM_TARGETS_SLOT_IMAGES", c.slots)
		if err := FromEnv().ValidateSlotImages(); err != nil {
			t.Errorf("%q / %q refused: %v", c.workspace, c.slots, err)
		}
	}
}

func TestAnImageNoReleaseProducesIsRefusedByName(t *testing.T) {
	for _, c := range []struct{ workspace, slots, bad string }{
		{"qits/qits-workspace", "qits/", "qits/qits-workspace"},
		{"qits/project-agent", "qits/", "qits/project-agent"},
		{"qits/build-images", "qits/", "qits/build-images"},
		{"qits/workspace", "qits/workspace,registry.qits.example.test/qits/qits-workspace", "registry.qits.example.test/qits/qits-workspace"},
		{"qits/workspace", "other/", "other/"},
	} {
		t.Setenv("QITS_SYSTEM_TARGETS_WORKSPACE_IMAGE", c.workspace)
		t.Setenv("QITS_SYSTEM_TARGETS_SLOT_IMAGES", c.slots)
		err := FromEnv().ValidateSlotImages()
		if err == nil {
			t.Errorf("%q / %q passed, want %q refused", c.workspace, c.slots, c.bad)
			continue
		}
		if !strings.Contains(err.Error(), `"`+c.bad+`"`) || !strings.Contains(err.Error(), "qits/workspace") {
			t.Errorf("error %q does not name %q and the released images", err, c.bad)
		}
	}
}
