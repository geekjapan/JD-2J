package legacy

import (
	"strings"

	"github.com/geekjapan/JD-2J/internal/filename"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

func allowedCase(r api.Request) bool {
	name, ok := strings.CutPrefix(r.URL, "https://legacy.invalid/")
	if !ok {
		return false
	}
	switch name {
	case "metadata", "existing", "missing":
		return r.Method == api.FetchMetadata
	case "redirect", "missing-location", "not-found":
		return r.Method == api.CrawlLinks
	case "rate-limit", "after-redirect", "unsupported":
		return r.Method == api.CheckAvailability
	}
	return false
}

func observation(method api.Method, r api.Result) (api.Result, error) {
	if r.Plan != nil || r.Matched || len(r.Methods) != 0 ||
		r.Status != "ok" && r.Status != "temporary" && r.Status != "not-found" ||
		r.Metadata != nil && (method != api.FetchMetadata || !filename.Valid(r.Metadata.Name) || r.Metadata.Size == nil || *r.Metadata.Size < 0 || r.Metadata.MIME != "") ||
		r.URL != "" && method != api.FetchMetadata || len(r.Links) > 1 || len(r.Links) > 0 && method != api.CrawlLinks ||
		r.RetryAfterMS < 0 || r.RetryAfterMS > 86400000 || r.RetryAfterMS > 0 && (method != api.CheckAvailability || r.Status != "temporary") {
		return api.Result{}, api.Denied
	}
	return r, nil
}
