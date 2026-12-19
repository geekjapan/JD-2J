package pluginapi

import (
	"mime"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/geekjapan/JD-2J/internal/filename"
	"github.com/geekjapan/JD-2J/internal/network"
)

func ordered[T ~string](values []T, max int) bool {
	if len(values) > max {
		return false
	}
	for i, v := range values {
		if i > 0 && v <= values[i-1] {
			return false
		}
	}
	return true
}

func (p Permissions) Validate() error {
	if p.Origins == nil || p.Features == nil || !ordered(p.Origins, 32) || !ordered(p.Features, 16) {
		return Invalid
	}
	for _, s := range p.Origins {
		u, err := network.Parse(s)
		if err != nil || network.Origin(u) != s || len(s) > 320 || strings.ContainsAny(s, "*?#") {
			return Denied
		}
	}
	for _, f := range p.Features {
		switch f {
		case "http", "session", "download", "metadata", "links", "sleep", "authenticate", "charge", "write", "secret", "log", "temporary", "random":
		default:
			return Denied
		}
	}
	return nil
}

func (p Permissions) Allows(raw, feature string) bool {
	u, err := network.Parse(raw)
	return err == nil && utf8.ValidString(raw) && strings.IndexFunc(raw, unicode.IsSpace) < 0 &&
		(feature != "download" || strings.HasPrefix(raw, u.Scheme+"://") && !strings.ContainsAny(raw, "?#")) &&
		slices.Contains(p.Origins, network.Origin(u)) && (feature == "" || slices.Contains(p.Features, feature))
}

func (p Permissions) subset(of Permissions) bool {
	for _, o := range p.Origins {
		if !slices.Contains(of.Origins, o) {
			return false
		}
	}
	for _, f := range p.Features {
		if !slices.Contains(of.Features, f) {
			return false
		}
	}
	return true
}

// Grant is supplied by Core for an authenticated principal and one installed manifest.
type Grant struct {
	Pinned       string
	User, System Permissions
	Limits       Limits
}

func (g Grant) Check(m Manifest) error {
	if err := m.Validate(); err != nil {
		return err
	}
	if g.Pinned != m.Digest() || g.User.Validate() != nil || g.System.Validate() != nil ||
		!m.Permissions.subset(g.User) || !m.Permissions.subset(g.System) || !m.Limits.Within(g.Limits) {
		return Denied
	}
	return nil
}

func (g Grant) Request(m Manifest, r Request) error {
	if r.API != Version {
		return UnknownVersion
	}
	if err := g.Check(m); err != nil {
		return err
	}
	if !slices.Contains(m.Methods, r.Method) {
		return Unsupported
	}
	if !m.Permissions.Allows(r.URL, "") {
		return Denied
	}
	re, err := regexp.Compile(m.Pattern)
	if err != nil {
		return Invalid
	}
	re.Longest()
	if match := re.FindStringIndex(r.URL); len(match) != 2 || match[0] != 0 || match[1] != len(r.URL) {
		return Denied
	}
	if (r.AccountRef != "" || r.Method == Authenticate || r.Method == RefreshSession) && (!slices.Contains(m.Permissions.Features, "authenticate") || !Identifier(r.AccountRef) || r.OperationID == "") {
		return Denied
	}
	return nil
}

func (g Grant) Plan(m Manifest, p Plan, now time.Time) error {
	if p.API != Version {
		return UnknownVersion
	}
	if err := g.Check(m); err != nil {
		return err
	}
	if p.ExpiresMS < 1 || p.ExpiresMS <= now.UnixMilli() {
		return Expired
	}
	if p.Retries < 0 || p.Retries > 10 || !p.Retryable {
		return RetryUnsafe
	}
	if !m.Permissions.Allows(p.URL, "download") {
		return Denied
	}
	if len(p.Headers) > 0 || p.SessionRef != "" || p.BodyRef != "" {
		return Denied
	}
	if p.Method != "GET" || len(p.Postprocess) > 0 {
		return Unsupported
	}
	if !filename.Valid(p.Name) || p.Size != nil && *p.Size < 0 || p.SHA256 != "" && !digest.MatchString(p.SHA256) || p.BytesPerSecond < 0 ||
		p.Connections < 1 || p.Connections > 16 || p.Connections > 1 && !p.Split || p.Split && !p.Resume {
		return Invalid
	}
	if p.MIME != "" {
		if _, _, err := mime.ParseMediaType(p.MIME); err != nil || len(p.MIME) > 128 {
			return Invalid
		}
	}
	return nil
}
