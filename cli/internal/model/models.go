package model

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
)

const (
	SchemaVersionV1 = 1
	SHA256Prefix    = "sha256:"
	SignatureHeader = "X-ABR-Signature"
	SignaturePrefix = "hmac-sha256:"
)

// CLIVersion can be overridden at build time via -ldflags "-X github.com/cdsap/agent-build-reuse/cli/internal/model.CLIVersion=v0.1.0".
var CLIVersion = "0.1.0-SNAPSHOT"

var (
	ErrUnauthorized   = errors.New("unauthorized store access")
	ErrUntrusted      = errors.New("untrusted manifest")
	ErrCorruptedBlob  = errors.New("corrupted blob")
	ErrConflict       = errors.New("artifact conflict")
	ErrIncomplete     = errors.New("incomplete checkpoint")
	ErrInvalidID      = errors.New("invalid identifier")
	ErrStorage        = errors.New("storage error")
	ErrUnsupportedVer = errors.New("unsupported schema version")
)

var (
	idRegex           = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	repoIDRegex       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,255}$`)
	gitObjRegex       = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	sha256HexRegex    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	cacheKeyRegex     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,256}$`)
	windowsDriveRegex = regexp.MustCompile(`^[A-Za-z]:`)
)

// Domain models matching Kotlin core schema v1 JSON serialization byte-for-byte.

type SourceState struct {
	SchemaVersion        int      `json:"schemaVersion"`
	GitTreeSHA           *string  `json:"gitTreeSha,omitempty"`
	HeadCommitSHA        *string  `json:"headCommitSha,omitempty"`
	ExternalInputsDigest string   `json:"externalInputsDigest"`
	ExternalInputKeys    []string `json:"externalInputKeys"`
	UntrackedPolicy      string   `json:"untrackedPolicy"`
	HasStagedChanges     bool     `json:"hasStagedChanges"`
	HasUnstagedChanges   bool     `json:"hasUnstagedChanges"`
	HasUntrackedFiles    bool     `json:"hasUntrackedFiles"`
}

type AgentSession struct {
	SchemaVersion int         `json:"schemaVersion"`
	RepositoryID  string      `json:"repositoryId"`
	Namespace     string      `json:"namespace"`
	SessionID     string      `json:"sessionId"`
	WorktreeID    string      `json:"worktreeId"`
	BaseCommitSHA string      `json:"baseCommitSha"`
	SourceState   SourceState `json:"sourceState"`
	CreatedAt     string      `json:"createdAt"`
	FinishedAt    *string     `json:"finishedAt,omitempty"`
}

type ToolchainInfo struct {
	GradleVersion  string            `json:"gradleVersion"`
	JavaVersion    string            `json:"javaVersion"`
	JavaVendor     string            `json:"javaVendor"`
	OSName         string            `json:"osName"`
	OSArch         string            `json:"osArch"`
	PluginVersions map[string]string `json:"pluginVersions"`
}

type BuildInvocation struct {
	SchemaVersion     int           `json:"schemaVersion"`
	InvocationID      string        `json:"invocationId"`
	SessionID         string        `json:"sessionId"`
	Sequence          int64         `json:"sequence"`
	SourceBefore      SourceState   `json:"sourceBefore"`
	SourceAfter       *SourceState  `json:"sourceAfter,omitempty"`
	RequestedTasks    []string      `json:"requestedTasks"`
	RedactedArguments []string      `json:"redactedArguments"`
	Toolchain         ToolchainInfo `json:"toolchain"`
	Outcome           string        `json:"outcome"`
	StartedAt         string        `json:"startedAt"`
	FinishedAt        *string       `json:"finishedAt,omitempty"`
}

type TaskOutputMetadata struct {
	LogicalPath string  `json:"logicalPath"`
	Digest      *string `json:"digest,omitempty"`
	SizeBytes   *int64  `json:"sizeBytes,omitempty"`
	Provenance  string  `json:"provenance"`
}

type TaskExecution struct {
	SchemaVersion  int                  `json:"schemaVersion"`
	InvocationID   string               `json:"invocationId"`
	BuildIdentity  string               `json:"buildIdentity"`
	TaskPath       string               `json:"taskPath"`
	Outcome        string               `json:"outcome"`
	DurationMs     int64                `json:"durationMs"`
	NativeCacheKey *string              `json:"nativeCacheKey,omitempty"`
	Outputs        []TaskOutputMetadata `json:"outputs"`
}

type TaskJournalRecord struct {
	SchemaVersion      int             `json:"schemaVersion"`
	InvocationID       string          `json:"invocationId"`
	SessionID          string          `json:"sessionId"`
	BuildIdentity      string          `json:"buildIdentity"`
	Tasks              []TaskExecution `json:"tasks"`
	RecordedAt         string          `json:"recordedAt"`
	BuildFinishedClean bool            `json:"buildFinishedCleanly"`
	AnyTaskFailed      bool            `json:"anyTaskFailed"`
}

type InvocationRecord struct {
	SchemaVersion         int             `json:"schemaVersion"`
	Invocation            BuildInvocation `json:"invocation"`
	Completed             bool            `json:"completed"`
	EligibleForCheckpoint bool            `json:"eligibleForCheckpoint"`
	IneligibilityReason   *string         `json:"ineligibilityReason,omitempty"`
	ExitCode              *int            `json:"exitCode,omitempty"`
	Tasks                 []TaskExecution `json:"tasks"`
}

type ActiveInvocationPointer struct {
	SchemaVersion int    `json:"schemaVersion"`
	SessionID     string `json:"sessionId"`
	InvocationID  string `json:"invocationId"`
	CreatedAt     string `json:"createdAt"`
}

type CacheServiceEvent struct {
	SchemaVersion int     `json:"schemaVersion"`
	InvocationID  string  `json:"invocationId"`
	SessionID     string  `json:"sessionId"`
	NativeKey     string  `json:"nativeKey"`
	Operation     string  `json:"operation"`
	Origin        string  `json:"origin"`
	Hit           bool    `json:"hit"`
	SizeBytes     int64   `json:"sizeBytes"`
	PayloadDigest *string `json:"payloadDigest,omitempty"`
	Timestamp     string  `json:"timestamp"`
}

type StagedEntryMetadata struct {
	SchemaVersion int    `json:"schemaVersion"`
	NativeKey     string `json:"nativeKey"`
	PayloadDigest string `json:"payloadDigest"`
	SizeBytes     int64  `json:"sizeBytes"`
	Origin        string `json:"origin"`
	InvocationID  string `json:"invocationId"`
	StoredAt      string `json:"storedAt"`
}

type TaskKeyObservation struct {
	SchemaVersion      int    `json:"schemaVersion"`
	TaskPath           string `json:"taskPath"`
	NativeKey          string `json:"nativeKey"`
	Origin             string `json:"origin"`
	InvocationSequence int64  `json:"invocationSequence"`
	SourceTreeSHA      string `json:"sourceTreeSha"`
	Provenance         string `json:"provenance"`
}

type CacheEntry struct {
	SchemaVersion   int     `json:"schemaVersion"`
	NativeKey       string  `json:"nativeKey"`
	PayloadDigest   string  `json:"payloadDigest"`
	SizeBytes       int64   `json:"sizeBytes"`
	Origin          string  `json:"origin"`
	InvocationID    string  `json:"invocationId"`
	StagingLocation *string `json:"stagingLocation,omitempty"`
}

type CompatibilityRequirements struct {
	BuildSystem               string            `json:"buildSystem,omitempty"`
	GradleVersion             string            `json:"gradleVersion"`
	JavaMajorVersion          string            `json:"javaMajorVersion"`
	JavaVendor                string            `json:"javaVendor"`
	XcodeVersion              string            `json:"xcodeVersion,omitempty"`
	XcodeBuild                string            `json:"xcodeBuild,omitempty"`
	SwiftVersion              string            `json:"swiftVersion,omitempty"`
	SDKVersion                string            `json:"sdkVersion,omitempty"`
	RustVersion               string            `json:"rustVersion,omitempty"`
	CargoVersion              string            `json:"cargoVersion,omitempty"`
	RustTarget                string            `json:"rustTarget,omitempty"`
	CMakeVersion              string            `json:"cmakeVersion,omitempty"`
	NinjaVersion              string            `json:"ninjaVersion,omitempty"`
	CompilerVersion           string            `json:"compilerVersion,omitempty"`
	GoVersion                 string            `json:"goVersion,omitempty"`
	NodeVersion               string            `json:"nodeVersion,omitempty"`
	OSFamily                  string            `json:"osFamily"`
	OSArch                    string            `json:"osArch"`
	RequiresSameWorkspacePath bool              `json:"requiresSameWorkspacePath"`
	WorkspacePathDigest       *string           `json:"workspacePathDigest,omitempty"`
	PluginVersions            map[string]string `json:"pluginVersions"`
	ExtraEnvironmentDigest    *string           `json:"extraEnvironmentDigest,omitempty"`
}

type StateArtifact struct {
	SchemaVersion int                       `json:"schemaVersion"`
	Kind          string                    `json:"kind"`
	Profile       string                    `json:"profile"`
	LogicalPath   string                    `json:"logicalPath"`
	BlobDigest    string                    `json:"blobDigest"`
	SizeBytes     int64                     `json:"sizeBytes"`
	Compatibility CompatibilityRequirements `json:"compatibility"`
}

type TrustPolicy struct {
	ProducerType            string `json:"producerType"`
	ProducerIdentity        string `json:"producerIdentity"`
	AllowIncrementalHistory bool   `json:"allowIncrementalHistory"`
	AllowTestEvidenceReuse  bool   `json:"allowTestEvidenceReuse"`
}

type Checkpoint struct {
	SchemaVersion         int             `json:"schemaVersion"`
	CheckpointID          string          `json:"checkpointId"`
	RepositoryID          string          `json:"repositoryId"`
	Namespace             string          `json:"namespace"`
	SourceState           SourceState     `json:"sourceState"`
	SelectedInvocationIDs []string        `json:"selectedInvocationIds"`
	RequestedTaskCoverage []string        `json:"requestedTaskCoverage"`
	CacheEntries          []CacheEntry    `json:"cacheEntries"`
	StateArtifacts        []StateArtifact `json:"stateArtifacts"`
	TrustPolicy           TrustPolicy     `json:"trustPolicy"`
	CreatedAt             string          `json:"createdAt"`
}

type CommitBinding struct {
	SchemaVersion    int    `json:"schemaVersion"`
	RepositoryID     string `json:"repositoryId"`
	Namespace        string `json:"namespace"`
	CommitSHA        string `json:"commitSha"`
	TreeSHA          string `json:"treeSha"`
	CheckpointID     string `json:"checkpointId"`
	CheckpointDigest string `json:"checkpointDigest"`
	Revision         int64  `json:"revision"`
	PublishedAt      string `json:"publishedAt"`
}

type BlobRef struct {
	Digest    string
	SizeBytes int64
}

type BatchMissingRequest struct {
	SchemaVersion int      `json:"schemaVersion"`
	Digests       []string `json:"digests"`
}

type BatchMissingResponse struct {
	SchemaVersion  int      `json:"schemaVersion"`
	MissingDigests []string `json:"missingDigests"`
}

// Digests & HMAC signing

func SHA256Bytes(b []byte) string {
	sum := sha256.Sum256(b)
	return SHA256Prefix + hex.EncodeToString(sum[:])
}

func SHA256String(s string) string {
	return SHA256Bytes([]byte(s))
}

func SHA256Parts(parts []string) string {
	return SHA256String(strings.Join(parts, "\x00"))
}

func SHA256File(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return SHA256Prefix + hex.EncodeToString(h.Sum(nil)), n, nil
}

func SHA256Hex(digest string) (string, error) {
	if err := RequireValidSHA256(digest); err != nil {
		return "", err
	}
	return strings.TrimPrefix(digest, SHA256Prefix), nil
}

func RequireValidSHA256(digest string) error {
	if !strings.HasPrefix(digest, SHA256Prefix) {
		return fmt.Errorf("%w: digest missing sha256: prefix: %q", ErrInvalidID, digest)
	}
	hexPart := strings.TrimPrefix(digest, SHA256Prefix)
	if !sha256HexRegex.MatchString(hexPart) {
		return fmt.Errorf("%w: invalid sha256 hex: %q", ErrInvalidID, digest)
	}
	return nil
}

func RepoKey(repositoryID string) (string, error) {
	if err := RequireValidRepositoryID(repositoryID); err != nil {
		return "", err
	}
	return strings.TrimPrefix(SHA256String(repositoryID), SHA256Prefix), nil
}

func SignManifest(secret, repositoryID, namespace string, payload []byte) string {
	if IsEd25519PrivateKey(secret) {
		return signManifestEd25519(secret, repositoryID, namespace, payload)
	}
	if IsEd25519PublicKey(secret) {
		// Public keys can only verify, never sign.
		return ""
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(repositoryID))
	mac.Write([]byte{0})
	mac.Write([]byte(namespace))
	mac.Write([]byte{0})
	mac.Write(payload)
	return SignaturePrefix + hex.EncodeToString(mac.Sum(nil))
}

func VerifyManifest(secret, repositoryID, namespace string, payload []byte, provided string) bool {
	if strings.TrimSpace(provided) == "" || strings.TrimSpace(secret) == "" {
		return false
	}
	if IsEd25519Key(secret) {
		return verifyManifestEd25519(secret, repositoryID, namespace, payload, provided)
	}
	if strings.HasPrefix(strings.TrimSpace(provided), Ed25519SignaturePrefix) {
		return false
	}
	expected := SignManifest(secret, repositoryID, namespace, payload)
	return hmac.Equal([]byte(expected), []byte(provided))
}

// Canonical recursive sorted-key JSON matching Kotlin CanonicalJson.encodeCanonical.

func CanonicalMarshal(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var generic any
	if err := dec.Decode(&generic); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := writeCanonical(&buf, generic); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeCanonical(buf *bytes.Buffer, v any) error {
	switch val := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if val {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case json.Number:
		buf.WriteString(val.String())
	case string:
		b, err := marshalStringNoHTML(val)
		if err != nil {
			return err
		}
		buf.Write(b)
	case []any:
		buf.WriteByte('[')
		for i, elem := range val {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonical(buf, elem); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, err := marshalStringNoHTML(k)
			if err != nil {
				return err
			}
			buf.Write(kb)
			buf.WriteByte(':')
			if err := writeCanonical(buf, val[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	default:
		b, err := json.Marshal(val)
		if err != nil {
			return err
		}
		buf.Write(b)
	}
	return nil
}

func marshalStringNoHTML(s string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func ManifestDigest(v any) (string, error) {
	b, err := CanonicalMarshal(v)
	if err != nil {
		return "", err
	}
	return SHA256Bytes(b), nil
}

func DecodeVersioned[T any](data []byte, expectedVersion int) (T, error) {
	var zero T
	var probe struct {
		SchemaVersion *int `json:"schemaVersion"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return zero, err
	}
	if probe.SchemaVersion != nil && *probe.SchemaVersion != expectedVersion {
		return zero, fmt.Errorf("%w: got %d expected %d", ErrUnsupportedVer, *probe.SchemaVersion, expectedVersion)
	}
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		return zero, err
	}
	return out, nil
}

// Strict identifier & path validators

func RequireValidID(name, value string) error {
	if !idRegex.MatchString(value) || strings.Contains(value, "..") {
		return fmt.Errorf("%w: %s=%q", ErrInvalidID, name, value)
	}
	return nil
}

func RequireValidRepositoryID(value string) error {
	if !repoIDRegex.MatchString(value) || strings.Contains(value, "..") || strings.HasPrefix(value, "/") || strings.HasSuffix(value, "/") {
		return fmt.Errorf("%w: repositoryId=%q", ErrInvalidID, value)
	}
	return nil
}

func RequireValidNamespace(value string) error {
	return RequireValidID("namespace", value)
}

func RequireValidGitObjectID(name, value string) error {
	if !gitObjRegex.MatchString(value) {
		return fmt.Errorf("%w: %s=%q", ErrInvalidID, name, value)
	}
	return nil
}

func RequireValidCacheKey(key string) error {
	if !cacheKeyRegex.MatchString(key) || strings.Contains(key, "..") {
		return fmt.Errorf("%w: cacheKey=%q", ErrInvalidID, key)
	}
	return nil
}

func RequireValidLogicalPath(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" || strings.HasPrefix(raw, "/") || strings.Contains(raw, "\\") || strings.ContainsRune(raw, 0) || windowsDriveRegex.MatchString(raw) {
		return "", fmt.Errorf("%w: logicalPath=%q", ErrInvalidID, raw)
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%w: control char in logicalPath=%q", ErrInvalidID, raw)
		}
	}
	trimmed := strings.TrimSuffix(raw, "/")
	if trimmed == "" {
		return "", fmt.Errorf("%w: logicalPath=%q", ErrInvalidID, raw)
	}
	parts := strings.Split(trimmed, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: unsafe logicalPath=%q", ErrInvalidID, raw)
		}
	}
	return trimmed, nil
}

func NewUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func StrPtr(s string) *string { return &s }
func IntPtr(i int) *int       { return &i }
