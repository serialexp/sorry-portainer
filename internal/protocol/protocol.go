package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

var (
	hostIDPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	stackNamePattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	secretNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
)

// ValidHostID reports whether id is a valid host identity. Host IDs appear in
// certificate URIs, relay messages, and master-side directory names.
func ValidHostID(id string) bool { return hostIDPattern.MatchString(id) }

// ValidHostPrefix reports whether p is a valid resource prefix: the start of
// every Podman name an agent manages.
func ValidHostPrefix(p string) bool { return hostIDPattern.MatchString(p) }

// ValidStackName reports whether n is a valid stack name. Stack names become
// directory names and Compose project suffixes.
func ValidStackName(n string) bool { return stackNamePattern.MatchString(n) }

// ValidSecretName reports whether n is a valid stack secret name. Secret names
// become file names on the master and in a container's /run/secrets.
func ValidSecretName(n string) bool { return secretNamePattern.MatchString(n) }

// Secret limits. A stack's whole secret set travels in one relay message, so
// the total is kept well under MaxMessageSize after base64 expansion.
const (
	MaxSecretSize        = 64 << 10
	MaxSecretsPerStack   = 64
	MaxStackSecretsTotal = 1 << 20
)

// Version 4 added stack secrets (secrets.sync, secrets.retain, and the
// secret fields of HostInfo). Version 5 added registry logins
// (registries.sync, registries.test, HostInfo.RegistrySetID).
const Version = 6

// MaxMessageSize bounds one encoded relay message in either direction. Stack
// operation output is capped at 1 MiB before JSON escaping, and inventories are
// one message per request, so 4 MiB leaves room for escaping without admitting
// unbounded payloads.
const MaxMessageSize = 4 << 20

// MaxInFlight bounds concurrent requests on one agent session. The server
// refuses requests beyond it and the agent refuses to run more than it.
const MaxInFlight = 32

// Message types.
const (
	TypeHello    = "hello"
	TypeRequest  = "request"
	TypeResponse = "response"
	// TypeCancel asks the agent to cancel the in-flight request with the same ID.
	// Cancellation is best effort; the server has already stopped waiting.
	TypeCancel = "cancel"
	// TypeProgress tells the server how far the in-flight request with the
	// same ID got; its payload is a Progress. The agent sends any number
	// before the request's response, and only for operations that report
	// progress, which only servers that read it ask for. Progress is
	// advisory: the server may drop all but the latest.
	TypeProgress = "progress"
)

// Progress is the payload of a TypeProgress message.
type Progress struct {
	Step string `json:"step"`
}

// Error codes carried in Error.Code.
const (
	CodeOperationFailed  = "operation_failed"
	CodeUnknownOperation = "unknown_operation"
	CodeBusy             = "busy"
	CodeResponseTooLarge = "response_too_large"
)

type Message struct {
	Version   int    `json:"version"`
	ID        string `json:"id"`
	Type      string `json:"type"`
	Operation string `json:"operation,omitempty"`
	HostID    string `json:"host_id,omitempty"`
	// TimeoutMS is the request's remaining time budget. It is relative, not an
	// absolute deadline, so host clock skew cannot shorten or extend it.
	TimeoutMS int64           `json:"timeout_ms,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Error     *Error          `json:"error,omitempty"`
}
type Error struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

// ErrMessageTooLarge reports an encoded message above MaxMessageSize.
var ErrMessageTooLarge = errors.New("protocol message too large")

func Encode(m Message) ([]byte, error) {
	if m.Version == 0 {
		m.Version = Version
	}
	b, e := json.Marshal(m)
	if e != nil {
		return nil, e
	}
	if len(b) > MaxMessageSize {
		return nil, ErrMessageTooLarge
	}
	return b, nil
}
func Decode(b []byte) (Message, error) {
	if len(b) > MaxMessageSize {
		return Message{}, ErrMessageTooLarge
	}
	var m Message
	if e := json.Unmarshal(b, &m); e != nil {
		return m, fmt.Errorf("decode protocol message: %w", e)
	}
	if m.Version != Version || m.ID == "" || m.Type == "" {
		return m, errors.New("invalid protocol message")
	}
	return m, nil
}

type HostInfo struct {
	HostID        string `json:"host_id"`
	Prefix        string `json:"prefix"`
	Hostname      string `json:"hostname"`
	EngineVersion string `json:"engine_version"`
	// SwapActive warns that tmpfs pages and agent memory, which hold
	// secrets, may be written to a swap device.
	SwapActive bool `json:"swap_active"`
	// SecretsReady is true when the agent's secret hook and socket are in
	// place; SecretsProblem says why not.
	SecretsReady   bool   `json:"secrets_ready"`
	SecretsProblem string `json:"secrets_problem,omitempty"`
	// RegistrySetID is the ID of the registry login set the agent holds,
	// empty when it holds none (for example after a reboot).
	RegistrySetID string `json:"registry_set_id,omitempty"`
}

// RegistryLogin is one registry login. Key is a registry or a namespace in
// it, in its stored spelling (registries.NormalizeKey). The password is sent
// as base64 so the message size does not depend on JSON escaping. Passwords
// are never logged.
type RegistryLogin struct {
	Key      string `json:"key"`
	Username string `json:"username"`
	Password []byte `json:"password"`
}

// RegistrySync replaces the agent's whole set of registry logins.
type RegistrySync struct {
	SetID  string          `json:"set_id"`
	Logins []RegistryLogin `json:"logins"`
}

// RegistrySynced answers a RegistrySync once the set is committed.
type RegistrySynced struct {
	SetID string `json:"set_id"`
}

// RegistryTest asks the agent to sign in to a login's registry with it.
type RegistryTest struct {
	Login RegistryLogin `json:"login"`
}

// Kinds of a failed registry test.
const (
	RegistryTestDenied      = "denied"
	RegistryTestUnreachable = "unreachable"
	RegistryTestTLS         = "tls"
)

// RegistryTestResult is the outcome of a RegistryTest. Message is written by
// the agent, never copied from the registry or Podman.
type RegistryTestResult struct {
	OK      bool   `json:"ok"`
	Failure string `json:"failure,omitempty"`
	Message string `json:"message,omitempty"`
}

// SecretSync replaces one stack's secret set in the agent's memory. An empty
// set forgets the stack. Values are never logged.
type SecretSync struct {
	Stack   string            `json:"stack"`
	Secrets map[string][]byte `json:"secrets"`
}

// SecretSyncResult reports what a sync changed on the agent.
type SecretSyncResult struct {
	Stack   string   `json:"stack"`
	Changed []string `json:"changed,omitempty"`
	Removed []string `json:"removed,omitempty"`
	// Restarted lists containers restarted to pick up changed values.
	Restarted []string `json:"restarted,omitempty"`
	// Problems lists restarts or checks that failed; the values were stored.
	Problems []string `json:"problems,omitempty"`
	// Started is true when the stack was waiting for these secrets to come
	// back up after a reboot and was brought up.
	Started bool `json:"started,omitempty"`
}

// SecretRetain makes the agent forget every stack not listed. The master
// sends it after pushing a host's full set.
type SecretRetain struct {
	Stacks []string `json:"stacks"`
}

// RecentWindow is how far back the agent reads Podman's events for a
// container's recent restarts and health failures.
const RecentWindow = 15 * time.Minute

// Recent is what happened to a container within RecentWindow, from Podman's
// events. Durations are whole seconds before the agent answered, measured on
// the agent host's clock, and at least 1 when set.
type Recent struct {
	// RecentRestarts counts restarts by the restart policy. A restart by a
	// user resets Podman's restart count, so it never counts.
	RecentRestarts int `json:"recent_restarts,omitempty"`
	// LastRestartAgo is how long ago the latest of them was, 0 without one.
	LastRestartAgo int64 `json:"last_restart_ago_s,omitempty"`
	// UnhealthyAgo is how long ago the health check last reported the
	// container unhealthy, 0 when it did not within the window.
	UnhealthyAgo int64 `json:"unhealthy_ago_s,omitempty"`
}

// Container is one container as Podman lists it. Status is Podman's
// human-readable status without the health result ("Up 2 hours"). Health is
// the health check's result ("healthy", "unhealthy", "starting", ...), empty
// for a container without a health check. Restarts counts restarts by the
// container's restart policy since it was last started by a user.
type Container struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Image    string `json:"image"`
	State    string `json:"state"`
	Status   string `json:"status"`
	Health   string `json:"health,omitempty"`
	Restarts int    `json:"restarts,omitempty"`
	Recent
}
type StartRequest struct {
	ContainerID string `json:"container_id"`
}
type StartResult struct {
	ContainerID string `json:"container_id"`
	HostID      string `json:"host_id"`
	Started     bool   `json:"started"`
}
type Stack struct {
	Name        string `json:"name"`
	Project     string `json:"project"`
	ComposeYAML string `json:"compose_yaml,omitempty"`
	Status      string `json:"status"`
	Version     int    `json:"version"`
	// Secrets lists the stack secrets the Compose file uses (Inspect only).
	Secrets []string `json:"secrets,omitempty"`
	// Desired is "up" or "down": the state the agent brings the stack back to
	// after the host reboots. Empty for a stack that was never started.
	Desired string `json:"desired,omitempty"`
	// Waiting says why a stack whose desired state is up has not been brought
	// up since the host booted, for example because its secrets have not
	// arrived.
	Waiting string `json:"waiting,omitempty"`
	// WaitingLogin is the repository whose pull a registry refused, when the
	// stack waits for a registry login (registries.Repository spelling).
	WaitingLogin string `json:"waiting_login,omitempty"`
	// WaitingLoginKey and WaitingLoginState are set by the master for a
	// stack waiting for a login: the saved login that matches, and a Login*
	// state.
	WaitingLoginKey   string `json:"waiting_login_key,omitempty"`
	WaitingLoginState string `json:"waiting_login_state,omitempty"`
	// Environment is the active revision's environment (Inspect and saves
	// only). Values are configuration, shown and edited in the dashboard;
	// secrets belong in stack secrets.
	Environment map[string]string `json:"environment,omitempty"`
	// Services lists the Compose services with the state of their containers,
	// in file order. A service with several containers has one entry each.
	Services []StackService `json:"services,omitempty"`
}

// StackService is one container of a stack's service, or the service itself
// when it has none. State is Podman's container state ("running", "exited",
// ...), "absent" for a service with no container, or "unknown" when the agent
// cannot read Podman. Status, Health, Restarts and Recent are as in
// Container.
type StackService struct {
	Service   string `json:"service"`
	Container string `json:"container,omitempty"`
	Image     string `json:"image,omitempty"`
	State     string `json:"state"`
	Status    string `json:"status,omitempty"`
	Health    string `json:"health,omitempty"`
	Restarts  int    `json:"restarts,omitempty"`
	Recent
}

// StackSaved answers a save: the saved stack and, when the save changed the
// environment of a stack whose desired state is up, the `up` that applied
// it. A failed `up` is reported here, not as an error: the revision exists.
type StackSaved struct {
	Stack
	Operation *StackOperation `json:"operation,omitempty"`
}

type StackVersion struct {
	Version int `json:"version"`
}

// StackRevisionRequest names one revision of a stack to read.
type StackRevisionRequest struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
}

type StackOperation struct {
	Name      string `json:"name"`
	Operation string `json:"operation"`
	Output    string `json:"output,omitempty"`
	Success   bool   `json:"success"`
}

// StackImagesRequest asks whether a stack's images are still what their
// tags point to. Force skips the agent's cached registry answers.
type StackImagesRequest struct {
	Name  string `json:"name"`
	Force bool   `json:"force,omitempty"`
}

// StackImages answers a StackImagesRequest: one entry per declared service,
// in Compose file order.
type StackImages struct {
	Name     string         `json:"name"`
	Services []ServiceImage `json:"services"`
}

// Image statuses of a ServiceImage.
const (
	// ImageCurrent: the service runs what its tag points to now.
	ImageCurrent = "current"
	// ImageBehind: the tag points to another image, or the image is not on
	// the host yet.
	ImageBehind = "behind"
	// ImageUnknown: the registry could not be asked or did not answer.
	ImageUnknown = "unknown"
	// ImagePinned: the reference names a digest, which cannot move.
	ImagePinned = "pinned"
	// ImageLocal: a localhost/ image or a service without image, built on the host.
	ImageLocal = "local"
	// ImageUnchecked: the reference cannot be known yet, for example an
	// image name with variables in a stack without containers.
	ImageUnchecked = "unchecked"
)

// ServiceImage is the image state of one service.
type ServiceImage struct {
	Service string `json:"service"`
	// Image is the reference checked: the container's image as Podman
	// names it, or the Compose file's for a service without a container.
	Image  string `json:"image,omitempty"`
	Status string `json:"status"`
	// Registry is the registry the image lives in, as people write it ("docker.io").
	Registry string `json:"registry,omitempty"`
	// RunningDigest is the digest of the image the service runs (or, without
	// a container, the local image the reference names); empty when unknown.
	RunningDigest string `json:"running_digest,omitempty"`
	// LatestDigest is what the tag points to, from the last good check.
	LatestDigest string `json:"latest_digest,omitempty"`
	// LatestCreated is when the image LatestDigest names was built (unix
	// seconds), set only when the service is behind and the registry said.
	LatestCreated int64 `json:"latest_created,omitempty"`
	// CheckedAt is when the registry last answered (unix seconds), 0 if never.
	CheckedAt int64 `json:"checked_at,omitempty"`
	// Error says why the status is unknown or unchecked, and stays set with
	// the last good answer when the latest check failed.
	Error string `json:"error,omitempty"`
	// Failure is the kind of the latest registry failure (ImageFailure*),
	// set whenever the status is unknown because of one.
	Failure string `json:"failure,omitempty"`
	// Login is the key of the registry login the agent signed in with, empty
	// when it holds none for this image.
	Login string `json:"login,omitempty"`
	// LoginKey and LoginState are set by the master when the registry
	// refused (Failure denied): the saved login that matches the image, and
	// which of the Login* states explains the refusal.
	LoginKey   string `json:"login_key,omitempty"`
	LoginState string `json:"login_state,omitempty"`
}

// Why a registry refused a host, as the master works it out from its saved
// logins and the host's set.
const (
	// LoginNone: no saved login matches the image.
	LoginNone = "none"
	// LoginNotOnHost: a saved login matches, but the host doesn't have the
	// current set.
	LoginNotOnHost = "not_on_host"
	// LoginRefused: the host has the login and the registry refused it.
	LoginRefused = "refused"
)

// Kinds of a ServiceImage's Failure.
const (
	// ImageFailureDenied: the registry refused the credentials or asked for
	// some. Docker Hub also answers so for a repository that does not exist.
	ImageFailureDenied = "denied"
	// ImageFailureNotFound: the registry has no such tag.
	ImageFailureNotFound = "not_found"
	// ImageFailureUnreachable: no answer, a timeout, or a server error.
	ImageFailureUnreachable = "unreachable"
)

// Steps a stacks.update reports as progress.
const (
	UpdatePulling    = "pulling"
	UpdateRecreating = "recreating"
)

// StackUpdateRequest pulls the images of Services and, when the stack runs
// and every pull worked, recreates them together. The agent reports
// UpdatePulling, then UpdateRecreating when it recreates.
type StackUpdateRequest struct {
	Name     string   `json:"name"`
	Services []string `json:"services"`
}

type StackSave struct {
	Name        string `json:"name"`
	ComposeYAML string `json:"compose_yaml"`
	// Environment is configuration, stored in plain text on the agent host
	// with each revision; use stack secrets for passwords and keys. Absent or
	// null keeps the current environment (none for a new stack); an object,
	// even an empty one, replaces it.
	Environment     map[string]string `json:"environment"`
	ExpectedVersion *int              `json:"expected_version,omitempty"`
}
type Volume struct {
	Name       string `json:"name"`
	Driver     string `json:"driver"`
	Mountpoint string `json:"mountpoint"`
	// Mounts lists the containers of this agent's prefix that mount the volume.
	Mounts []VolumeMount `json:"mounts,omitempty"`
	// SizeBytes is the total size of the volume's files as the last background scan measured it.
	// It is nil until the first scan of the volume completes.
	SizeBytes *int64 `json:"size_bytes,omitempty"`
	// SizeMeasuredAt is when that scan measured SizeBytes, in RFC 3339.
	SizeMeasuredAt string `json:"size_measured_at,omitempty"`
	// SizePartial is set when some files could not be read, so SizeBytes is a lower bound.
	SizePartial bool `json:"size_partial,omitempty"`
	// MountedOutsidePrefix is set when a container outside this agent's prefix mounts the volume.
	MountedOutsidePrefix bool `json:"mounted_outside_prefix,omitempty"`
}

// VolumeMount is one container's use of a named volume.
type VolumeMount struct {
	ContainerID string `json:"container_id"`
	Container   string `json:"container"`
	Destination string `json:"destination"`
	Mode        string `json:"mode"`
	State       string `json:"state"`
}

// VolumeDetail is a volume with what podman inspect adds to the list entry.
type VolumeDetail struct {
	Volume
	Created string            `json:"created,omitempty"`
	Labels  map[string]string `json:"labels,omitempty"`
}

type VolumeRequest struct {
	Name string `json:"name"`
}
type Image struct {
	ID      string   `json:"id"`
	Tags    []string `json:"tags,omitempty"`
	Size    int64    `json:"size"`
	Created int64    `json:"created"`
	// Containers lists the containers of this agent's prefix that run the image.
	Containers []ImageUse `json:"containers,omitempty"`
	// UsedOutsidePrefix is set when a container outside this agent's prefix runs the image.
	UsedOutsidePrefix bool `json:"used_outside_prefix,omitempty"`
}

// ImageUse is a container of this agent's prefix that runs an image.
type ImageUse struct {
	ContainerID string `json:"container_id"`
	Container   string `json:"container"`
	State       string `json:"state"`
}

// ImageDetail is an image with its configuration and its build steps.
type ImageDetail struct {
	Image
	Platform   string       `json:"platform"`
	Command    []string     `json:"command,omitempty"`
	Entrypoint []string     `json:"entrypoint,omitempty"`
	WorkingDir string       `json:"working_dir,omitempty"`
	Ports      []string     `json:"ports,omitempty"`
	Env        []string     `json:"env,omitempty"`
	Layers     []ImageLayer `json:"layers,omitempty"`
}

// ImageLayer is one build step of an image, oldest first.
type ImageLayer struct {
	CreatedBy string `json:"created_by"`
	Size      int64  `json:"size"`
}

type ImageRequest struct {
	ID string `json:"id"`
}

// Removed names the volume or image that a remove operation deleted.
type Removed struct {
	ID string `json:"id"`
}
