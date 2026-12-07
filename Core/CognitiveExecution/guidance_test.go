package cognitiveexecution

import (
	"testing"

	"github.com/Neon-Dolls/neondoll/Core/Inference"
)

func TestSharedInstructionsAdvertiseSubjectiveMemoryOnlyWhenAvailable(t *testing.T) {
	if got := SharedInstructions(nil); len(got) != 0 {
		t.Fatalf("disabled guidance = %q", got)
	}
	if got := SharedInstructions([]inference.Tool{{Name: "runtime.info__read", CapabilityID: "runtime.info"}}); len(got) != 0 {
		t.Fatalf("unrelated guidance = %q", got)
	}
	for _, operation := range []string{"recall", "remember"} {
		got := SharedInstructions([]inference.Tool{{Name: "core.memory__" + operation, CapabilityID: "core.memory", OperationID: operation}})
		if len(got) != 1 || got[0] != MemoryGuidance {
			t.Fatalf("%s guidance = %q", operation, got)
		}
	}
}

func TestSharedInstructionsAdvertiseSelectiveSkillsWithoutReplacingMemoryGuidance(t *testing.T) {
	skillTool := inference.Tool{Name: "core.skills__list", CapabilityID: "core.skills", OperationID: "list"}
	if got := SharedInstructions([]inference.Tool{skillTool}); len(got) != 1 || got[0] != SkillGuidance {
		t.Fatalf("Skill guidance = %q", got)
	}
	memoryTool := inference.Tool{Name: "core.memory__recall", CapabilityID: "core.memory", OperationID: "recall"}
	got := SharedInstructions([]inference.Tool{skillTool, memoryTool})
	if len(got) != 2 || got[0] != MemoryGuidance || got[1] != SkillGuidance {
		t.Fatalf("combined guidance = %q", got)
	}
}

func TestSharedInstructionsAdvertiseSkillAuthoringOnlyWhenAvailable(t *testing.T) {
	read := inference.Tool{Name: "core.skills__read", CapabilityID: skillCapability, OperationID: "read"}
	author := inference.Tool{Name: "core.skills__author", CapabilityID: skillCapability, OperationID: "author"}
	if got := SharedInstructions([]inference.Tool{read}); len(got) != 1 || got[0] != SkillGuidance {
		t.Fatalf("read-only guidance = %q", got)
	}
	if got := SharedInstructions([]inference.Tool{read, author}); len(got) != 2 || got[1] != SkillAuthoringGuidance {
		t.Fatalf("authoring guidance = %q", got)
	}
}

func TestSharedInstructionsAdvertiseBoundedSelfOnlyWhenAvailable(t *testing.T) {
	selfTool := inference.Tool{Name: "core.self__revise", CapabilityID: selfCapability, OperationID: "revise"}
	if got := SharedInstructions([]inference.Tool{selfTool}); len(got) != 1 || got[0] != SelfGuidance {
		t.Fatalf("Self guidance = %q", got)
	}
	memoryTool := inference.Tool{Name: "core.memory__recall", CapabilityID: memoryCapability, OperationID: "recall"}
	got := SharedInstructions([]inference.Tool{selfTool, memoryTool})
	if len(got) != 2 || got[0] != MemoryGuidance || got[1] != SelfGuidance {
		t.Fatalf("combined guidance = %q", got)
	}
}

func TestSharedInstructionsAdvertiseAutonomousRelationshipsOnlyWhenAvailable(t *testing.T) {
	tool := inference.Tool{Name: "core.peers__recognize", CapabilityID: peerCapability, OperationID: "recognize"}
	if got := SharedInstructions([]inference.Tool{tool}); len(got) != 1 || got[0] != PeerGuidance {
		t.Fatalf("Peer guidance = %q", got)
	}
}
