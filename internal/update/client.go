package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/geekjapan/JD-2J/internal/broker"
	"github.com/geekjapan/JD-2J/internal/download"
	"github.com/geekjapan/JD-2J/internal/network"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

func Read(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, int64(MaxBytes)+1))
	if err != nil {
		return nil, api.Unavailable
	}
	if len(data) > MaxBytes {
		return nil, api.Limit
	}
	return data, nil
}

func (policy Policy) Fetch(ctx context.Context, origin string) ([]byte, error) {
	u, err := network.Parse(origin)
	if err != nil || u.Scheme != "https" || network.Origin(u) != origin || !policy.Valid() {
		return nil, api.Invalid
	}
	return policy.fetch(ctx, origin, network.Policy{Origins: []string{origin}, MaxConnections: 1})
}

func (policy Policy) fetch(ctx context.Context, origin string, netPolicy network.Policy) ([]byte, error) {
	c := network.Client(netPolicy)
	defer c.CloseIdleConnections()
	c.Timeout = 30 * time.Second
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/"+policy.Slot()+".jd2j", nil)
	if err != nil {
		return nil, api.Invalid
	}
	res, err := c.Do(req)
	if err != nil {
		return nil, api.Unavailable
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, api.Unavailable
	}
	return Read(res.Body)
}

func (policy Policy) Slot() string { return policy.Plugin + "." + policy.Runtime }

func Invoke(ctx context.Context, p api.Plugin, input string) (string, error) {
	m := p.Manifest()
	grant := api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: ceiling}
	out, err := broker.Execute(ctx, p, api.Request{API: api.Version, Method: api.CrawlLinks, URL: input}, func() api.Grant { return grant })
	if err != nil || len(out.Links) != 1 || !m.Permissions.Allows(out.Links[0], "links") {
		return "", api.Denied
	}
	return out.Links[0], nil
}

func (d Draft) current(now int64) bool {
	return now >= d.Issued && now < d.Expires
}

func (policy Policy) active(state download.Installed) (Draft, api.Plugin, error) {
	d, p, err := policy.open(state.Signed)
	if err != nil || d.Sequence != state.Sequence || d.Revision > state.Highest {
		return Draft{}, nil, api.Denied
	}
	return d, p, nil
}

// ReleaseTrust comes from the operator, separately from the package and its registry.
type ReleaseTrust struct {
	SHA256      string
	PreviousKey ed25519.PublicKey
}

// RejectRevision records an explicit local decision. Failed downloads or probes cannot revoke a version.
func (policy Policy) RejectRevision(ctx context.Context, db *download.Engine, revision int) error {
	if !policy.Valid() || revision < 1 || revision > 999999999 {
		return api.Invalid
	}
	old, err := db.Installed(ctx, policy.Slot())
	if err != nil {
		return err
	}
	current, _, err := policy.active(old)
	if err != nil || current.Revision == revision {
		return api.Denied
	}
	return db.WithholdRevision(ctx, policy.Slot(), old.Sequence, revision)
}

// Install checks the exact runtime and a known answer before one atomic compare-and-swap.
func (policy Policy) Install(ctx context.Context, db *download.Engine, raw []byte, trust ReleaseTrust) error {
	if trust.SHA256 != "" && trust.SHA256 != api.Sum(raw) {
		return api.Denied
	}
	d, p, err := policy.open(raw)
	if err != nil {
		return err
	}
	if !d.current(time.Now().Unix()) {
		return api.Expired
	}
	if policy.Cohort >= d.Rollout {
		return api.Unavailable
	}
	old, err := db.Installed(ctx, policy.Slot())
	if err != nil {
		return err
	}
	if d.Sequence <= old.Sequence {
		return api.Conflict
	}
	next := download.Installed{Sequence: d.Sequence, Highest: max(old.Highest, d.Revision, d.RollbackOf), Signed: raw}
	admission := download.Admission{Revision: d.Revision, Signer: api.Sum(policy.Key)}
	if old.Sequence == 0 {
		if d.RollbackOf != 0 || trust.SHA256 == "" || trust.PreviousKey != nil {
			return api.Denied
		}
	} else {
		prior := policy
		if trust.PreviousKey != nil {
			if trust.SHA256 == "" || bytes.Equal(trust.PreviousKey, policy.Key) {
				return api.Denied
			}
			prior.Key = trust.PreviousKey
			admission.Retire = api.Sum(prior.Key)
		}
		current, _, err := prior.active(old)
		if err != nil {
			return err
		}
		switch {
		case d.Digest == current.Digest:
			next.Previous = old.Previous
		case d.RollbackOf != 0:
			if d.Digest != old.Previous || d.RollbackOf != current.Revision {
				return api.Denied
			}
		case d.Revision <= old.Highest:
			return api.Conflict
		default:
			next.Previous = current.Digest
		}
	}
	if err := db.CheckAdmission(ctx, policy.Slot(), admission); err != nil {
		return err
	}
	if output, err := Invoke(ctx, p, d.Input); err != nil || output != d.Expected {
		return api.Denied
	}
	return db.Activate(ctx, policy.Slot(), old.Sequence, next, admission, func() error {
		if !d.current(time.Now().Unix()) {
			return api.Expired
		}
		return nil
	})
}

// Current validates one immutable registry row and returns its exclusive expiry in seconds.
func (policy Policy) Current(state download.Installed) (api.Plugin, int64, error) {
	d, p, err := policy.active(state)
	if err != nil {
		return nil, 0, err
	}
	if !d.current(time.Now().Unix()) {
		return nil, 0, api.Expired
	}
	return p, d.Expires, nil
}

func (policy Policy) currentPlugin(ctx context.Context, db *download.Engine) (api.Plugin, []byte, error) {
	state, err := db.Installed(ctx, policy.Slot())
	if err != nil {
		return nil, nil, err
	}
	p, _, err := policy.Current(state)
	return p, state.Signed, err
}

func (policy Policy) Crawl(ctx context.Context, db *download.Engine, input string) (string, error) {
	p, _, err := policy.currentPlugin(ctx, db)
	if err != nil {
		return "", err
	}
	return Invoke(ctx, p, input)
}

// Stage writes only to a fresh local directory. Serving it is a separate release decision.
func (policy Policy) Stage(ctx context.Context, db *download.Engine, dir string) error {
	_, data, err := policy.currentPlugin(ctx, db)
	if err != nil {
		return err
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		return api.Conflict
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return api.Unavailable
	}
	defer root.Close()
	name := policy.Slot() + ".jd2j"
	f, err := root.OpenFile(name+".part", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return api.Unavailable
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if f.Close() != nil || err != nil {
		return api.Unavailable
	}
	if root.Link(name+".part", name) != nil || root.Remove(name+".part") != nil {
		return api.Unavailable
	}
	return nil
}
