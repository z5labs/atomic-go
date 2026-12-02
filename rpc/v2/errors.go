package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	spb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/z5labs/atomic-go/rpc/v2/atomicpb"
)

// statusDetailsKey is the trailer that carries a status's details.
const statusDetailsKey = "grpc-status-details-bin"

// Error is a call that failed with a gRPC status, decoded. Every call
// through a [Conn] that fails with a gRPC status returns one.
//
// Atomic's error code is resolved in the order the contract's error
// documentation gives: from an atomic.ErrorInfo detail; otherwise from an
// "atomic:<NAME>: " prefix on the status message; otherwise it is
// ERROR_CODE_UNSPECIFIED. Use [CodeOf] to branch on it.
//
// An Error never holds credentials in text. Error, Message,
// [RemoteFailure].Message, Info's message and context values, and the
// message and ErrorInfo detail of the status that GRPCStatus returns have
// the userinfo, query and fragment of every URL in them removed, and the
// message as received is not kept. For an ERROR_CODE_REMOTE error whose
// JSON carries a url with userinfo, every occurrence of that userinfo and
// of its password alone is also removed, in both raw and JSON-escaped
// form. In text with no known URL, a userinfo that holds a space, a quote,
// a backtick or an angle bracket can't be told from the text around it,
// and is not removed. Only [RemoteFailure].URL holds a URL as atomicd
// sent it.
type Error struct {
	// GRPCCode is the gRPC status code.
	GRPCCode codes.Code

	// Code is Atomic's error code: Info's code when the status carries an
	// ErrorInfo, otherwise the code the message prefix names, otherwise
	// ERROR_CODE_UNSPECIFIED. A prefix naming a code this contract
	// revision does not know gives ERROR_CODE_UNSPECIFIED, and an
	// ErrorInfo code this revision does not know is kept as its number.
	Code atomicpb.ErrorCode

	// Name is the code's name as the message prefix sent it, without
	// "ERROR_CODE_", kept even when this revision's enum does not know
	// it; ERROR_CODE_UNSPECIFIED keeps its full spelling. With no prefix,
	// Name is the prefix form of Code when Info gave a code this revision
	// knows, and empty otherwise.
	Name string

	// Message is the text after the prefix, or the whole message when
	// there is no prefix, with credentials removed from every URL. When
	// the ErrorInfo came as the bare message described in the package
	// documentation, Message is taken from Info's message instead, since
	// gRPC may have replaced the status message.
	Message string

	// Info is the status's atomic.ErrorInfo, or nil when it carries none,
	// with credentials removed from every URL in its message and its
	// context values.
	Info *atomicpb.ErrorInfo

	// Remote is the structured failure of an ERROR_CODE_REMOTE error, or
	// nil when Code is another code or the message does not hold one.
	Remote *RemoteFailure

	// Trailer is the status's trailing metadata, such as Record's
	// atomic-record-error entry, without grpc-status-details-bin, whose
	// content is decoded into Info. It is empty when there is none.
	Trailer metadata.MD

	// status is the status as received, with credentials removed from its
	// message. Its code is replaced by GRPCCode on the way out.
	status *status.Status
}

// RemoteFailure is the JSON that atomicd's sync handlers put after the
// prefix of an ERROR_CODE_REMOTE status.
type RemoteFailure struct {
	// Stage is the phase of the sync that failed, such as "connect",
	// "advertise", "send", "fetch" or "download".
	Stage string

	// Variant classifies the failure, such as "remote_error",
	// "authentication_failed" or "change_not_found".
	Variant string

	// URL is the remote's URL exactly as atomicd sent it. It can hold
	// credentials, in its userinfo or its query, so don't log it or show
	// it to anyone. For stage "download" with variant "change_not_found"
	// it holds the hash of the missing change instead of a URL.
	URL string

	// Message describes the failure, with credentials removed from every
	// URL in it.
	Message string
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("rpc: ")
	b.WriteString(e.GRPCCode.String())
	if name := e.displayName(); name != "" {
		b.WriteString(": ")
		b.WriteString(name)
	}
	b.WriteString(": ")
	b.WriteString(e.Message)
	return b.String()
}

// displayName is the name Error shows for the code.
func (e *Error) displayName() string {
	if e.Name != "" {
		return e.Name
	}
	if e.Code != atomicpb.ErrorCode_ERROR_CODE_UNSPECIFIED {
		return e.Code.String()
	}
	return ""
}

// GRPCStatus returns the status the call failed with: its code is GRPCCode,
// its message is the message received, and its details are those received,
// with credentials removed from every URL in the message and in an
// ErrorInfo detail's message and context values. When the ErrorInfo came
// bare, the details are that ErrorInfo alone, in place of what gRPC made of
// it. GRPCStatus lets status.Code and status.FromError read an Error, and
// anything that wraps one.
func (e *Error) GRPCStatus() *status.Status {
	if e.status == nil {
		return status.New(e.GRPCCode, redactURLs(e.Message))
	}
	p := e.status.Proto()
	p.Code = int32(e.GRPCCode)
	return status.FromProto(p)
}

// Unwrap returns the error of the status GRPCStatus returns.
func (e *Error) Unwrap() error {
	return e.GRPCStatus().Err()
}

// CodeOf returns the Code of the first [*Error] in err's chain, or
// ERROR_CODE_UNSPECIFIED when there is none.
func CodeOf(err error) atomicpb.ErrorCode {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return atomicpb.ErrorCode_ERROR_CODE_UNSPECIFIED
}

// decodeError returns err as an *Error when err is a gRPC status error, or
// wraps one, reading the status's details from trailer when it must. A
// wrapped status is decoded from the status itself, and the errors that
// wrapped it are dropped. Any other error, io.EOF and an error already
// holding an *Error included, is returned unchanged.
func decodeError(err error, trailer metadata.MD) error {
	if err == nil || err == io.EOF {
		return err
	}
	var already *Error
	if errors.As(err, &already) {
		return err
	}
	var gs interface{ GRPCStatus() *status.Status }
	if !errors.As(err, &gs) {
		return err
	}
	st := gs.GRPCStatus()
	if st == nil {
		return err
	}
	return newError(st, trailer)
}

// newError decodes st, which arrived with trailer.
func newError(st *status.Status, trailer metadata.MD) *Error {
	e := &Error{GRPCCode: st.Code(), Trailer: trailer.Copy()}
	// The details are decoded into Info; left here they would carry its
	// message as atomicd sent it.
	delete(e.Trailer, statusDetailsKey)

	info, bare := errorInfo(st, trailer)
	msg := st.Message()
	if bare {
		msg = info.GetMessage()
	}

	name, text, prefixed := splitPrefix(msg)
	e.Message = redactURLs(text)
	if prefixed {
		e.Name = name
		e.Code = codeNamed(name)
	}
	if info != nil {
		info = redactInfo(info)
		e.Info = info
		e.Code = info.GetCode()
		if !prefixed {
			e.Name = nameOf(e.Code)
		}
	}
	if e.Code == atomicpb.ErrorCode_ERROR_CODE_REMOTE {
		e.Remote = decodeRemote(text)
	}

	scrub := redactURLs
	if e.Remote != nil {
		url := e.Remote.URL
		scrub = func(s string) string {
			return redactURLs(hideUserinfo(s, url))
		}
		e.Message = scrub(text)
		e.Remote.Message = scrub(e.Remote.Message)
		if e.Info != nil {
			e.Info.Message = scrub(e.Info.GetMessage())
			for k, v := range e.Info.GetContext() {
				e.Info.Context[k] = scrub(v)
			}
		}
	}

	p := st.Proto()
	p.Message = scrub(st.Message())
	details := p.Details
	if bare {
		// What gRPC made of a bare ErrorInfo's context is not details.
		details = nil
	}
	p.Details = nil
	for _, d := range details {
		if !d.MessageIs((*atomicpb.ErrorInfo)(nil)) {
			p.Details = append(p.Details, d)
			continue
		}
		// An ErrorInfo detail is replaced by the redacted Info, and one
		// that did not decode is dropped.
		if a := infoAny(e.Info); a != nil {
			p.Details = append(p.Details, a)
		}
	}
	if bare {
		if a := infoAny(e.Info); a != nil {
			p.Details = append(p.Details, a)
		}
	}
	e.status = status.FromProto(p)
	return e
}

// redactInfo returns a copy of info with credentials removed from every URL
// in its message and its context values.
func redactInfo(info *atomicpb.ErrorInfo) *atomicpb.ErrorInfo {
	info = proto.CloneOf(info)
	info.Message = redactURLs(info.GetMessage())
	for k, v := range info.GetContext() {
		info.Context[k] = redactURLs(v)
	}
	return info
}

// infoAny returns info packed as a status detail, or nil when info is nil
// or does not marshal.
func infoAny(info *atomicpb.ErrorInfo) *anypb.Any {
	if info == nil {
		return nil
	}
	a, err := anypb.New(info)
	if err != nil {
		return nil
	}
	return a
}

// errorInfo returns the atomic.ErrorInfo st carries, or nil. bare reports
// that the ErrorInfo was the whole of the details trailer rather than a
// detail of a google.rpc.Status there.
//
// gRPC decodes the details trailer as a google.rpc.Status, so a bare
// ErrorInfo is recognised from what gRPC did with it: the trailer doesn't
// decode as a google.rpc.Status; or gRPC refused the status it decoded,
// because its code did not match the status code; or the status it decoded
// holds fields a google.rpc.Status doesn't have, such as ErrorInfo's
// request_id.
func errorInfo(st *status.Status, trailer metadata.MD) (info *atomicpb.ErrorInfo, bare bool) {
	received := st.Proto()
	if info := infoDetail(received.GetDetails()); info != nil {
		return info, false
	}
	raw := trailer.Get(statusDetailsKey)
	if len(raw) != 1 {
		return nil, false
	}
	b := []byte(raw[0])

	var sent spb.Status
	if proto.Unmarshal(b, &sent) == nil {
		if info := infoDetail(sent.GetDetails()); info != nil {
			return info, false
		}
		accepted := proto.Equal(&sent, received)
		if accepted && len(sent.ProtoReflect().GetUnknown()) == 0 {
			// A google.rpc.Status with no ErrorInfo in it.
			return nil, false
		}
	}

	info = &atomicpb.ErrorInfo{}
	if proto.Unmarshal(b, info) != nil {
		return nil, false
	}
	return info, true
}

// infoDetail returns the first detail that is an atomic.ErrorInfo, or nil.
func infoDetail(details []*anypb.Any) *atomicpb.ErrorInfo {
	for _, d := range details {
		info := &atomicpb.ErrorInfo{}
		if !d.MessageIs(info) {
			continue
		}
		if d.UnmarshalTo(info) == nil {
			return info
		}
	}
	return nil
}

// splitPrefix splits an "atomic:<NAME>: <text>" message into its name and
// text. prefixed is false, and text is msg, when msg has no such prefix.
func splitPrefix(msg string) (name, text string, prefixed bool) {
	rest, ok := strings.CutPrefix(msg, "atomic:")
	if !ok {
		return "", msg, false
	}
	name, text, ok = strings.Cut(rest, ":")
	if !ok || !isCodeName(name) {
		return "", msg, false
	}
	if text != "" {
		text, ok = strings.CutPrefix(text, " ")
		if !ok {
			return "", msg, false
		}
	}
	return name, text, true
}

// isCodeName reports whether name can be an ErrorCode name in a prefix.
func isCodeName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

// codeNamed returns the code a prefix name names, or ERROR_CODE_UNSPECIFIED
// when this revision does not know it.
func codeNamed(name string) atomicpb.ErrorCode {
	full := name
	if full != atomicpb.ErrorCode_ERROR_CODE_UNSPECIFIED.String() {
		full = "ERROR_CODE_" + name
	}
	if v, ok := atomicpb.ErrorCode_value[full]; ok {
		return atomicpb.ErrorCode(v)
	}
	return atomicpb.ErrorCode_ERROR_CODE_UNSPECIFIED
}

// nameOf returns the prefix name of code, or "" when this revision does not
// know it.
func nameOf(code atomicpb.ErrorCode) string {
	full, ok := atomicpb.ErrorCode_name[int32(code)]
	if !ok {
		return ""
	}
	if code == atomicpb.ErrorCode_ERROR_CODE_UNSPECIFIED {
		return full
	}
	return strings.TrimPrefix(full, "ERROR_CODE_")
}

// decodeRemote decodes the JSON after an ERROR_CODE_REMOTE prefix, or
// returns nil when text is not a JSON object of that shape. Message is
// left as atomicd sent it; [newError] scrubs credentials from it.
func decodeRemote(text string) *RemoteFailure {
	var v *struct {
		Stage   string `json:"stage"`
		Variant string `json:"variant"`
		URL     string `json:"url"`
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(text), &v) != nil || v == nil {
		return nil
	}
	return &RemoteFailure{
		Stage:   v.Stage,
		Variant: v.Variant,
		URL:     v.URL,
		Message: v.Message,
	}
}

// redactURLs returns s with the userinfo, query and fragment removed from
// every URL in it. A URL is a scheme followed by "://", running to the next
// space, quote, backtick or angle bracket. The userinfo is everything
// between "://" and the URL's last '@', so a password holding '/', '?', '#'
// or '@' is removed whole; a path or query holding an '@' loses what comes
// before it. A userinfo that itself holds a space, quote, backtick or angle
// bracket ends the match before the '@' and is not removed; see
// [hideUserinfo].
func redactURLs(s string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, "://")
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		start := i
		for start > 0 && isSchemeByte(s[start-1]) {
			start--
		}
		end := i + len("://")
		for end < len(s) && !isURLEnd(s[end]) {
			end++
		}
		b.WriteString(s[:start])
		if start == i {
			// No scheme, so not a URL.
			b.WriteString(s[i:end])
		} else {
			b.WriteString(redactURL(s[start:end], i-start))
		}
		s = s[end:]
	}
}

// redactURL returns u, whose scheme ends at schemeEnd, without its
// userinfo, query or fragment. The userinfo runs to the last '@' in u.
func redactURL(u string, schemeEnd int) string {
	scheme, rest := u[:schemeEnd], u[schemeEnd+len("://"):]
	if i := strings.LastIndexByte(rest, '@'); i >= 0 {
		rest = rest[i+1:]
	}
	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		rest = rest[:i]
	}
	return scheme + "://" + rest
}

// hideUserinfo replaces in message every occurrence of rawURL's userinfo,
// and of its password alone, with "***". Both the raw form and the
// JSON-escaped form are replaced. It catches what [redactURLs] can't see:
// a URL whose userinfo holds a space, quote, backtick or angle bracket.
func hideUserinfo(message, rawURL string) string {
	i := strings.Index(rawURL, "://")
	if i < 0 {
		return message
	}
	rest := rawURL[i+len("://"):]
	at := strings.LastIndexByte(rest, '@')
	if at <= 0 {
		return message
	}
	userinfo := rest[:at]
	message = replaceRawAndJSON(message, userinfo)
	if _, password, ok := strings.Cut(userinfo, ":"); ok && password != "" {
		message = replaceRawAndJSON(message, password)
	}
	return message
}

// replaceRawAndJSON replaces every occurrence of raw in s with "***", and
// also its JSON-escaped form when that differs.
func replaceRawAndJSON(s, raw string) string {
	s = strings.ReplaceAll(s, raw, "***")
	if esc := jsonEscape(raw); esc != raw {
		s = strings.ReplaceAll(s, esc, "***")
	}
	return s
}

// jsonEscape returns s as it appears inside a JSON string, or s when s
// does not marshal.
func jsonEscape(s string) string {
	b, err := json.Marshal(s)
	if err != nil || len(b) < 2 {
		return s
	}
	return string(b[1 : len(b)-1])
}

// isSchemeByte reports whether c can appear in a URL scheme.
func isSchemeByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'
}

// isURLEnd reports whether c ends a URL in running text.
func isURLEnd(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '"', '\'', '`', '<', '>':
		return true
	}
	return false
}

// clientStream decodes the errors of the stream it wraps into [*Error]s.
type clientStream struct {
	cs grpc.ClientStream
}

func (s *clientStream) Header() (metadata.MD, error) {
	md, err := s.cs.Header()
	return md, decodeError(err, nil)
}

func (s *clientStream) Trailer() metadata.MD { return s.cs.Trailer() }

func (s *clientStream) CloseSend() error { return decodeError(s.cs.CloseSend(), nil) }

func (s *clientStream) Context() context.Context { return s.cs.Context() }

func (s *clientStream) SendMsg(m any) error { return decodeError(s.cs.SendMsg(m), nil) }

// RecvMsg reads the trailer when the stream fails, since that is where the
// status's details and metadata are.
func (s *clientStream) RecvMsg(m any) error {
	err := s.cs.RecvMsg(m)
	if err == nil || err == io.EOF {
		return err
	}
	return decodeError(err, s.cs.Trailer())
}
