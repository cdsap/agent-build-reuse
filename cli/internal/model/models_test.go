package model

import (
	"testing"
)

func TestCanonicalMarshalAndHMAC(t *testing.T) {
	input := map[string]any{
		"z": 1,
		"a": map[string]any{"d": "x<y>&z", "b": true},
	}
	got, err := CanonicalMarshal(input)
	if err != nil {
		t.Fatalf("CanonicalMarshal failed: %v", err)
	}
	want := `{"a":{"b":true,"d":"x<y>&z"},"z":1}`
	if string(got) != want {
		t.Fatalf("got %s want %s", string(got), want)
	}

	sig := SignManifest("secret-key", "cdsap/demo", "default", got)
	if !VerifyManifest("secret-key", "cdsap/demo", "default", got, sig) {
		t.Fatal("expected valid HMAC signature to verify")
	}
	if VerifyManifest("wrong-secret", "cdsap/demo", "default", got, sig) {
		t.Fatal("expected wrong secret to fail verification")
	}
	if VerifyManifest("secret-key", "cdsap/other", "default", got, sig) {
		t.Fatal("expected different repository scope to fail verification")
	}
}

func TestIdentifiersAndLogicalPaths(t *testing.T) {
	for _, good := range []string{
		"app/build/libs",
		"core/build/classes/kotlin/main/com/example/Foo$Companion.class",
		"core/build/classes/kotlin/main/com/example/Model$$serializer.class",
		".gradle/9.7.1/executionHistory/executionHistory.bin",
	} {
		if _, err := RequireValidLogicalPath(good); err != nil {
			t.Fatalf("unexpected error for valid path %q: %v", good, err)
		}
	}
	for _, bad := range []string{"", "   ", "/etc/passwd", "app/../secret", `a\b`, "a/\x00b", "C:foo/bar", "a//b", "a/./b", "a/\nb"} {
		if _, err := RequireValidLogicalPath(bad); err == nil {
			t.Fatalf("expected invalid logical path %q to fail", bad)
		}
	}
	if err := RequireValidSHA256(SHA256String("hello")); err != nil {
		t.Fatalf("valid sha256 rejected: %v", err)
	}
	if err := RequireValidSHA256("sha256:nothex"); err == nil {
		t.Fatal("expected bad sha256 to fail")
	}
}
