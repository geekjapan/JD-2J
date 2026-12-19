// Package pluginapi defines the public wire types and permission checks shared by runtimes.
package pluginapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const Version = "1.0"
const MaxDocument = 1 << 20

type Fault string

func (f Fault) Error() string { return string(f) }

const (
	Invalid          Fault = "invalid"
	Unsupported      Fault = "unsupported"
	UnknownVersion   Fault = "unknown_version"
	Denied           Fault = "denied"
	Expired          Fault = "expired"
	RetryUnsafe      Fault = "retry_unsafe"
	Conflict         Fault = "intent_conflict"
	UnknownOperation Fault = "unknown_operation"
	Limit            Fault = "limit"
	Cancelled        Fault = "cancelled"
	Unavailable      Fault = "unavailable"
	Reconcile        Fault = "needs_reconciliation"
)

func Public(err error) error {
	if err == nil {
		return nil
	}
	var f Fault
	if errors.As(err, &f) {
		switch f {
		case Invalid, Unsupported, UnknownVersion, Denied, Expired, RetryUnsafe, Conflict, UnknownOperation, Limit, Cancelled, Unavailable, Reconcile:
			return f
		}
	}
	if errors.Is(err, context.Canceled) {
		return Cancelled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return Limit
	}
	return Invalid
}

// Matching the canonical bytes also excludes duplicate keys, case folding and unknown fields.
func Decode[T any](b []byte) (T, error) {
	var v, empty T
	if len(b) > MaxDocument || !utf8.Valid(b) || json.Unmarshal(b, &v) != nil {
		return empty, Invalid
	}
	out, err := json.Marshal(v)
	if err != nil || !bytes.Equal(b, out) {
		return empty, Invalid
	}
	return v, nil
}

func Sum(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

type Method string

const (
	MatchURL              Method = "match_url"
	NormalizeURL          Method = "normalize_url"
	ResolveLink           Method = "resolve_link"
	CrawlLinks            Method = "crawl_links"
	FetchMetadata         Method = "fetch_metadata"
	Authenticate          Method = "authenticate"
	RefreshSession        Method = "refresh_session"
	CheckAvailability     Method = "check_availability"
	PrepareDownload       Method = "prepare_download"
	HandleDownloadError   Method = "handle_download_error"
	GetPluginCapabilities Method = "get_plugin_capabilities"
	GetRateLimit          Method = "get_rate_limit"
	GetAccountStatus      Method = "get_account_status"
)

func (m Method) Valid() bool {
	switch m {
	case MatchURL, NormalizeURL, ResolveLink, CrawlLinks, FetchMetadata, Authenticate, RefreshSession, CheckAvailability, PrepareDownload, HandleDownloadError, GetPluginCapabilities, GetRateLimit, GetAccountStatus:
		return true
	}
	return false
}

type Source struct {
	Repository string `json:"repository"`
	Revision   string `json:"revision"`
	File       string `json:"file"`
	SHA256     string `json:"sha256"`
	License    string `json:"license"`
	Copyright  string `json:"copyright"`
}

var identifier = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,95}$`)
var version = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
var digest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func Identifier(s string) bool { return identifier.MatchString(s) }
func (s Source) Valid() bool {
	if !digest.MatchString(s.SHA256) {
		return false
	}
	for _, v := range []string{s.Repository, s.Revision, s.File, s.License, s.Copyright} {
		if len(v) > 512 || strings.TrimSpace(v) == "" || !utf8.ValidString(v) || strings.ContainsAny(v, "\x00\r\n") {
			return false
		}
	}
	return true
}

type Limits struct {
	Millis        int `json:"millis"`
	MemoryBytes   int `json:"memory_bytes"`
	Steps         int `json:"steps"`
	Requests      int `json:"requests"`
	ResponseBytes int `json:"response_bytes"`
}

func (l Limits) Within(cap Limits) bool {
	return l.Millis > 0 && l.Millis <= cap.Millis && l.MemoryBytes > 0 && l.MemoryBytes <= cap.MemoryBytes && l.Steps > 0 && l.Steps <= cap.Steps && l.Requests >= 0 && l.Requests <= cap.Requests && l.ResponseBytes >= 0 && l.ResponseBytes <= cap.ResponseBytes
}
func (l Limits) Valid() bool { return l.Within(Limits{60000, 256 << 20, 100000, 64, 16 << 20}) }

type Permissions struct {
	Origins  []string `json:"origins"`
	Features []string `json:"features"`
}

type Manifest struct {
	Schema       string      `json:"schema"`
	API          string      `json:"api"`
	ID           string      `json:"id"`
	Version      string      `json:"version"`
	Kind         string      `json:"kind"`
	Runtime      string      `json:"runtime"`
	Pattern      string      `json:"pattern"`
	Methods      []Method    `json:"methods"`
	Permissions  Permissions `json:"permissions"`
	Limits       Limits      `json:"limits"`
	Source       Source      `json:"source"`
	Dependencies []string    `json:"dependencies,omitempty"`
}

func (m Manifest) Digest() string {
	b, _ := json.Marshal(m)
	return Sum(b)
}

func (m Manifest) Validate() error {
	if m.Schema != Version || m.API != Version {
		return UnknownVersion
	}
	if !Identifier(m.ID) || !version.MatchString(m.Version) || !m.Source.Valid() || !m.Limits.Valid() || len(m.Pattern) == 0 || len(m.Pattern) > 1024 {
		return Invalid
	}
	if !slices.Contains([]string{"hoster", "crawler", "authentication", "resolver", "media", "extractor", "integration"}, m.Kind) || !slices.Contains([]string{"dsl", "wasm", "legacy", "sdk"}, m.Runtime) {
		return Unsupported
	}
	if _, err := regexp.Compile(m.Pattern); err != nil {
		return Invalid
	}
	if !ordered(m.Methods, 13) || len(m.Methods) == 0 || !ordered(m.Dependencies, 32) {
		return Invalid
	}
	for _, method := range m.Methods {
		if !method.Valid() {
			return Unsupported
		}
	}
	for _, id := range m.Dependencies {
		if !Identifier(id) || id == m.ID {
			return Invalid
		}
	}
	return m.Permissions.Validate()
}

type Plan struct {
	API            string            `json:"api"`
	URL            string            `json:"url"`
	Method         string            `json:"method"`
	Headers        map[string]string `json:"headers,omitempty"`
	BodyRef        string            `json:"body_ref,omitempty"`
	SessionRef     string            `json:"session_ref,omitempty"`
	Name           string            `json:"name"`
	Size           *int64            `json:"size,omitempty"`
	MIME           string            `json:"mime,omitempty"`
	ExpiresMS      int64             `json:"expires_ms"`
	Split          bool              `json:"split"`
	Resume         bool              `json:"resume"`
	Connections    int               `json:"connections"`
	BytesPerSecond int64             `json:"bytes_per_second"`
	SHA256         string            `json:"sha256,omitempty"`
	Postprocess    []string          `json:"postprocess,omitempty"`
	Retryable      bool              `json:"retryable"`
	Retries        int               `json:"retries"`
}

func DirectPlan(raw, name string, nowMS int64) *Plan {
	return &Plan{
		API: Version, URL: raw, Method: "GET", Name: name,
		Connections: 1, ExpiresMS: nowMS + 60000, Retryable: true, Retries: 1,
	}
}

type Request struct {
	API         string `json:"api"`
	Method      Method `json:"method"`
	URL         string `json:"url"`
	OperationID string `json:"operation_id,omitempty"`
	AccountRef  string `json:"account_ref,omitempty"`
}

type Metadata struct {
	Name string `json:"name,omitempty"`
	Size *int64 `json:"size,omitempty"`
	MIME string `json:"mime,omitempty"`
}

type Result struct {
	API          string    `json:"api"`
	Matched      bool      `json:"matched,omitempty"`
	URL          string    `json:"url,omitempty"`
	Links        []string  `json:"links,omitempty"`
	Metadata     *Metadata `json:"metadata,omitempty"`
	Plan         *Plan     `json:"plan,omitempty"`
	Methods      []Method  `json:"methods,omitempty"`
	RetryAfterMS int64     `json:"retry_after_ms,omitempty"`
	Status       string    `json:"status,omitempty"`
}

type Plugin interface {
	Manifest() Manifest
	Invoke(context.Context, Request, Host) (Result, error)
}

type Fetch struct {
	Method   string `json:"method"`
	URL      string `json:"url"`
	Body     []byte `json:"body,omitempty"`
	Follow   bool   `json:"follow"`
	Session  bool   `json:"session"`
	SkipBody bool   `json:"skip_body,omitempty"`
}

type Response struct {
	Status   int    `json:"status"`
	Body     []byte `json:"body"`
	Location string `json:"location,omitempty"`
}

type Host interface {
	Fetch(context.Context, Fetch) (Response, error)
	NowMS() int64
	Sleep(context.Context, int64) error
}
