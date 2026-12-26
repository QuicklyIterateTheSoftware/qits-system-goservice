// Package syserr defines structured HTTP refusal errors matching
// qits-system-service's SystemError and TargetRefusal wire format.
package syserr

import (
	"encoding/json"
	"errors"
	"net/http"
)

// Error codes matching TargetRefusal.java and SystemExceptionMapper.
const (
	NodeRemote                  = "NODE_REMOTE"
	TargetNameTaken             = "TARGET_NAME_TAKEN"
	TargetBusy                  = "TARGET_BUSY"
	TargetOffline               = "TARGET_OFFLINE"
	AlreadyRegistered           = "ALREADY_REGISTERED"
	ReservationsExceedTotal     = "RESERVATIONS_EXCEED_TOTAL"
	MaximumBelowReservation     = "MAXIMUM_BELOW_RESERVATION"
	SlotsExceedMemory           = "SLOTS_EXCEED_MEMORY"
	ReleaseMemoryExceedsMemory  = "RELEASE_MEMORY_EXCEEDS_MEMORY"
	ReleaseNeedsMirrors         = "RELEASE_NEEDS_MIRRORS"
	ReleaseMemoryNeverFits      = "RELEASE_MEMORY_NEVER_FITS"
	ReleaseTargetUnavailable    = "RELEASE_TARGET_UNAVAILABLE"
	ReleaseTargetsBusy          = "RELEASE_TARGETS_BUSY"
	ReleaseIsolationUnsupported = "RELEASE_ISOLATION_UNSUPPORTED"
	ProjectSessionsUnsupported  = "PROJECT_SESSIONS_UNSUPPORTED"
	ProjectRequired             = "PROJECT_REQUIRED"
	UnknownCapability           = "UNKNOWN_CAPABILITY"
	CapabilityUnsupported       = "CAPABILITY_UNSUPPORTED"
	NotAReleaseLease            = "NOT_A_RELEASE_LEASE"
	NotAReleaseWorkKey          = "NOT_A_RELEASE_WORK_KEY"
	LeaseExists                 = "LEASE_EXISTS"
	LeaseEnding                 = "LEASE_ENDING"
	LeaseIsPreparer             = "LEASE_IS_PREPARER"
	LeaseNotRunning             = "LEASE_NOT_RUNNING"
	LeaseIsAdhoc                = "LEASE_IS_ADHOC"
	NotAnAdhocLease             = "NOT_AN_ADHOC_LEASE"
	LeaseClaimed                = "LEASE_CLAIMED"
	LeaseNotClaimed             = "LEASE_NOT_CLAIMED"
	LeaseEnded                  = "LEASE_ENDED"
	NotYourLease                = "NOT_YOUR_LEASE"
	NotYourWorkVolume           = "NOT_YOUR_WORK_VOLUME"
	WorkVolumeInUse             = "WORK_VOLUME_IN_USE"
	WorkVolumeLost              = "WORK_VOLUME_LOST"
	WorkVolumeHeld              = "WORK_VOLUME_HELD"
	WorkVolumeTargetMismatch    = "WORK_VOLUME_TARGET_MISMATCH"
	RepositoryNotInProject      = "REPOSITORY_NOT_IN_PROJECT"
	UnknownMirror               = "UNKNOWN_MIRROR"
	SignInRunning               = "SIGN_IN_RUNNING"
	SignInNotSupported          = "SIGN_IN_NOT_SUPPORTED"
	NoWorkspaceImage            = "NO_WORKSPACE_IMAGE"
	ExecInProgress              = "EXEC_IN_PROGRESS"
	ExecTimeout                 = "EXEC_TIMEOUT"
	ExecFailed                  = "EXEC_FAILED"
	ExecLogWithheld             = "EXEC_LOG_WITHHELD"
	ExecLogGone                 = "EXEC_LOG_GONE"
	ExecRefused                 = "EXEC_REFUSED"
	NoSuchExec                  = "NO_SUCH_EXEC"
	NoSuchLease                 = "NO_SUCH_LEASE"
	NoSuchWorkVolume            = "NO_SUCH_WORK_VOLUME"
	TargetUnavailable           = "TARGET_UNAVAILABLE"
	DockerUnavailable           = "DOCKER_UNAVAILABLE"
	DockerFailed                = "DOCKER_FAILED"
	DockerTimeout               = "DOCKER_TIMEOUT"
	RunnerTimeout               = "RUNNER_TIMEOUT"
	RunnerTooOld                = "RUNNER_TOO_OLD"
	RunnerCannotRenew           = "RUNNER_CANNOT_RENEW"
	HealthCheckFailed           = "HEALTH_CHECK_FAILED"
	TerminalLimitReached        = "TERMINAL_LIMIT_REACHED"
	TerminalUnavailable         = "TERMINAL_UNAVAILABLE"
	CommissionFailed            = "COMMISSION_FAILED"
	PreparerNotOwned            = "PREPARER_NOT_OWNED"
	OnboardingUnavailable       = "ONBOARDING_UNAVAILABLE"
	WorkspacesUnavailable       = "WORKSPACES_UNAVAILABLE"
)

// ErrorBody is the JSON payload returned for API errors.
type ErrorBody struct {
	Code    string `json:"code,omitempty"`
	Error   string `json:"error,omitempty"`
	Message string `json:"message,omitempty"`
}

// Error is a domain or API refusal with an HTTP status and optional machine code.
type Error struct {
	Status  int
	Code    string
	Message string
	// Tag, when set, is written as the body's "error" (a peer's lower-case refusal name, such as
	// onboarding-unavailable) beside the code.
	Tag string
}

func (e *Error) Error() string {
	if e.Code != "" {
		return e.Code + ": " + e.Message
	}
	return e.Message
}

// New constructs an Error with explicit status, code, and message.
func New(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

func BadRequest(message string) *Error {
	return &Error{Status: http.StatusBadRequest, Message: message}
}

func BadRequestCode(code, message string) *Error {
	return &Error{Status: http.StatusBadRequest, Code: code, Message: message}
}

func Forbidden(code, message string) *Error {
	return &Error{Status: http.StatusForbidden, Code: code, Message: message}
}

func NotFound(message string) *Error {
	return &Error{Status: http.StatusNotFound, Message: message}
}

// LeaseNotFound is the 404 that says the lease is not there (or not the caller's). Callers end what
// they hold on its code, so a 404 for any other reason must not carry it (qits-4385).
func LeaseNotFound(id string) *Error {
	return New(http.StatusNotFound, NoSuchLease, "No lease "+id)
}

// WorkVolumeNotFound is the 404 that says the owner has no such work volume.
func WorkVolumeNotFound(workKey string) *Error {
	return New(http.StatusNotFound, NoSuchWorkVolume, "No work volume "+workKey)
}

// MessageOf is an error's message without its code.
func MessageOf(err error) string {
	var se *Error
	if errors.As(err, &se) {
		return se.Message
	}
	return err.Error()
}

func Conflict(code, message string) *Error {
	return &Error{Status: http.StatusConflict, Code: code, Message: message}
}

func TooManyRequests(code, message string) *Error {
	return &Error{Status: http.StatusTooManyRequests, Code: code, Message: message}
}

func BadGateway(code, message string) *Error {
	return &Error{Status: http.StatusBadGateway, Code: code, Message: message}
}

func ServiceUnavailable(code, message string) *Error {
	return &Error{Status: http.StatusServiceUnavailable, Code: code, Message: message}
}

// OnboardingUnavailableError is the 503 a declare or rotation answers when qits-onboarding could not
// mint the line's TARGET token (qits-4232): {"code":"ONBOARDING_UNAVAILABLE","error":"onboarding-unavailable"}.
func OnboardingUnavailableError(message string) *Error {
	return &Error{Status: http.StatusServiceUnavailable, Code: OnboardingUnavailable, Message: message, Tag: "onboarding-unavailable"}
}

func GatewayTimeout(code, message string) *Error {
	return &Error{Status: http.StatusGatewayTimeout, Code: code, Message: message}
}

// WriteError writes an Error (or generic 500) as JSON matching qits-system-service.
// TargetRefusal serializes as {"code": "...", "message": "..."} (omitting code when empty);
// SystemError serializes as {"error": "...", "code": "..."} or {"message": "..."}.
// Notice in OpenAPI ErrorBody has {error, code, message} — let's check both conventions.
func WriteError(w http.ResponseWriter, err error) {
	var se *Error
	if errors.As(err, &se) {
		WriteJSON(w, se.Status, ErrorBody{
			Code:    se.Code,
			Error:   se.Tag,
			Message: se.Message,
		})
		return
	}
	WriteJSON(w, http.StatusInternalServerError, ErrorBody{
		Message: err.Error(),
	})
}

// WriteJSON writes v as UTF-8 JSON with the given HTTP status code.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
