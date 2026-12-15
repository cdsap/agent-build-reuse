package runner

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestIsGradleCommandAndAugmentGradleCommand(t *testing.T) {
	for _, exe := range []string{"./gradlew", "/usr/bin/gradle", "gradlew.bat", "GRADLEW"} {
		if !isGradleCommand(exe) {
			t.Errorf("expected isGradleCommand(%q)=true", exe)
		}
	}
	if isGradleCommand("/bin/echo") {
		t.Error("expected isGradleCommand(/bin/echo)=false")
	}

	journalDir := filepath.Join(t.TempDir(), "journal")
	augmented := augmentGradleCommand([]string{"./gradlew", ":app:assemble"}, journalDir, "sess-42")
	if len(augmented) != 4 {
		t.Fatalf("expected 4 args, got %v", augmented)
	}
	if !strings.HasPrefix(augmented[2], "-PagentBuildReuse.journalDir=") || augmented[3] != "-PagentBuildReuse.sessionId=sess-42" {
		t.Fatalf("unexpected augmented flags: %v", augmented)
	}

	// Does not duplicate already-specified flags.
	existing := []string{"./gradlew", "-PagentBuildReuse.journalDir=/custom", "-PagentBuildReuse.sessionId=s1", "assemble"}
	again := augmentGradleCommand(existing, journalDir, "sess-99")
	if len(again) != len(existing) {
		t.Fatalf("expected no duplicate flags, got %v", again)
	}
}
