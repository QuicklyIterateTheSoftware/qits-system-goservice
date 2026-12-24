package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"qits.wohlben.eu/qits-integrations-golib/apicall"
	"qits.wohlben.eu/qits-system-goservice/internal/apigen"
	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

// maxBody caps a request body.
const maxBody = 4 << 20

// refusals are an operation's answers for the statuses a syserr.Error may have. One of another
// status is a 500: docs/openapi.yml has to name it first.
type refusals[A any] map[int]func(apigen.ErrorBody) A

// of is the answer of an operation that ended in err.
func (rs refusals[A]) of(answer A, err error) (A, error) {
	var se *syserr.Error
	if errors.As(err, &se) && rs[se.Status] != nil {
		return rs[se.Status](apigen.ErrorBody{Code: se.Code, Error: se.Tag, Message: se.Message}), nil
	}
	return answer, err
}

// failed is the body of a 500.
func failed(_ *http.Request, err error) any { return apigen.ErrorBody{Message: err.Error()} }

// httpCall is the request behind an operation's call.
type httpCall struct {
	r    *http.Request
	body *watched
}

type callKey struct{}

// requestOf is the request the operation serves, for what a call does not have: who sent it.
func requestOf(ctx context.Context) *http.Request { return ctx.Value(callKey{}).(*httpCall).r }

// watched is a request's body, which keeps its first character that is no space.
type watched struct {
	io.ReadCloser
	first byte
}

func (b *watched) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	for i := 0; i < n && b.first == 0; i++ {
		if c := p[i]; c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			b.first = c
		}
	}
	return n, err
}

// noBody reports whether the call sent no body, or null.
func noBody(ctx context.Context) bool {
	first := ctx.Value(callKey{}).(*httpCall).body.first
	return first == 0 || first == 'n'
}

// bodyOf reads a call's body, whose Body function read is. None is one without members.
func bodyOf[T any](read func(limit int64) (T, error)) (T, error) {
	v, err := read(maxBody)
	return v, unreadable(err)
}

// optionalBodyOf is bodyOf for a body the document does not require.
func optionalBodyOf[T any](read func(limit int64) (*T, error)) (T, error) {
	v, err := read(maxBody)
	if v == nil {
		var none T
		return none, unreadable(err)
	}
	return *v, nil
}

// unreadable is the refusal of a body that is no JSON or of another type.
func unreadable(err error) error {
	var tooLarge *http.MaxBytesError
	var wrong *json.UnmarshalTypeError
	var syntax *json.SyntaxError
	switch {
	case err == nil, errors.Is(err, io.EOF):
		return nil
	case errors.As(err, &tooLarge):
		return syserr.BadRequest("invalid JSON body: unexpected end of JSON input")
	case errors.As(err, &wrong):
		return syserr.BadRequest("invalid JSON body: " + shown(wrong))
	case errors.As(err, &syntax):
		return syserr.BadRequest("invalid JSON body: " + err.Error())
	}
	return syserr.BadRequest("could not read request body")
}

// bodyNames are the names callers know the bodies by, from the message of a body or a member of
// another type. A body without one here is told without it.
var bodyNames = map[string]string{
	"AddTargetMaintenanceScheduleRequest": "server.addTargetMaintenanceScheduleRequest", "ClaimLeaseRequest": "targets.ClaimInput",
	"CreateLeaseRequest": "targets.CreateLeaseInput", "CreateTargetRequest": "targets.CreateTargetInput", "ReportLeaseRequest": "targets.ReportInput",
	"SetTargetMaintenanceRequest": "server.setTargetMaintenanceRequest", "SetTargetRunnerImageRequest": "server.setTargetRunnerImageRequest",
	"SlotCounts": "targets.ReservationsInput", "StartExecRequest": "targets.StartExecInput", "LeaseRepository": "targets.RepositoryInput",
	"TargetBuildCacheGcRequest": "server.gcBuildCacheRequest", "TargetImageGcRequest": "server.gcImagesRequest",
	"SetTargetMirrorImageRequest": "server.setTargetMirrorImageRequest", "TargetVolumeGcRequest": "server.gcVolumesRequest",
	"TerminalRequest": "terminal.Request",
}

func shown(wrong *json.UnmarshalTypeError) string {
	if _, name, _ := strings.Cut(bodyNames[wrong.Struct], "."); wrong.Struct != "" {
		wrong.Struct = name
	}
	if wrong.Field != "" && wrong.Struct == "addTargetMaintenanceScheduleRequest" {
		wrong.Struct = ""
	}
	text := wrong.Error()
	if name, ok := bodyNames[wrong.Type.Name()]; ok {
		text = strings.Replace(text, wrong.Type.String(), name, 1)
	}
	return strings.Replace(text, " of type int32", " of type int", 1)
}

// member is the member name of a body, read as T: the document leaves it open, for one it does not
// check. in is the name of the body in the message.
func member[T any](raw json.RawMessage, in, name string) (v T, err error) {
	if raw == nil {
		return v, nil
	}
	var wrong *json.UnmarshalTypeError
	if err := json.Unmarshal(raw, &v); errors.As(err, &wrong) {
		wrong.Struct, wrong.Field = in, strings.TrimSuffix(name+"."+wrong.Field, ".")
		return v, syserr.BadRequest("invalid JSON body: " + wrong.Error())
	}
	return v, nil
}

// given is a parameter as the call has it, and "" when it has none: the operations tell a value
// the document lacks in their own words.
func given(v interface{ String() string }, err error) string {
	var wrong *apicall.ParameterError
	if errors.As(err, &wrong) {
		return wrong.Value
	}
	return v.String()
}

// orZero is what v points to, and the zero value when there is none.
func orZero[T any](v *T) T {
	if v == nil {
		var none T
		return none
	}
	return *v
}

// intPtr is v as the services take it.
func intPtr(v *int32) *int {
	if v == nil {
		return nil
	}
	n := int(*v)
	return &n
}

// decode reads the body of a request whose answer the handler writes itself. None is one without
// members.
func decode[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var v T
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err == nil && len(bytes.TrimSpace(raw)) > 0 {
		err = json.Unmarshal(raw, &v)
	}
	return v, unreadable(err)
}
