package download

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/geekjapan/JD-2J/internal/network"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

// Authority resolves current policy for a Core-authenticated principal, never a plugin claim.
type Authority func(principal string, intent Intent, current Lookup) (api.Grant, error)

// Lookup reads the same registry snapshot as the queue transaction. Do not retain it.
type Lookup func(slot string) (Installed, error)

type Effect struct {
	Kind        string `json:"kind"`
	Job         string `json:"job"`
	Account     string `json:"account"`
	Target      string `json:"target"`
	AmountMinor int64  `json:"amount_minor"`
	Currency    string `json:"currency"`
	ExpiresMS   int64  `json:"expires_ms"`
}

type Intent struct {
	Manifest api.Manifest `json:"manifest"`
	Plan     *api.Plan    `json:"plan,omitempty"`
	Effect   *Effect      `json:"effect,omitempty"`
	Trust    string       `json:"trust,omitempty"`
}

type Receipt struct {
	ID      string `json:"id"`
	State   string `json:"state"`
	Attempt int    `json:"attempt"`
}

var ticketFormat = regexp.MustCompile(`^[a-f0-9]{32}$`)
var reference = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,96}$`)
var currency = regexp.MustCompile(`^[A-Z]{3}$`)

// A missing grant on restart must never turn a plugin plan into a direct transfer.
const acceptedPlan = "jd2j:accepted"

func (e *Engine) check(principal string, x Intent) error {
	return e.checkWith(e.db, principal, x)
}

func (e *Engine) checkWith(db registryReader, principal string, x Intent) error {
	if e.opt.Authority == nil || !api.Identifier(principal) {
		return api.Denied
	}
	g, err := e.opt.Authority(principal, x, func(slot string) (Installed, error) {
		return installed(context.Background(), db, slot)
	})
	if err != nil {
		return err
	}
	if (x.Plan == nil) == (x.Effect == nil) {
		return api.Invalid
	}
	now := time.Now()
	if p := x.Plan; p != nil {
		if err := g.Plan(x.Manifest, *p, now); err != nil {
			return err
		}
		if specFor(p).Validate() != nil {
			return api.Invalid
		}
		if p.BytesPerSecond > 0 && (e.opt.BytesPerSecond == 0 || e.opt.BytesPerSecond > p.BytesPerSecond) {
			return api.Denied
		}
		return nil
	}
	if err := g.Check(x.Manifest); err != nil {
		return err
	}
	f := x.Effect
	if !reference.MatchString(f.Job) || !reference.MatchString(f.Account) || strings.ContainsAny(f.Target, "?#") || !x.Manifest.Permissions.Allows(f.Target, f.Kind) {
		return api.Denied
	}
	if now.UnixMilli() >= f.ExpiresMS {
		return api.Expired
	}
	switch f.Kind {
	case "charge":
		if f.AmountMinor < 1 || !currency.MatchString(f.Currency) {
			return api.Invalid
		}
	case "authenticate", "write":
		if f.AmountMinor != 0 || f.Currency != "" {
			return api.Invalid
		}
	default:
		return api.Unsupported
	}
	return nil
}

func specFor(p *api.Plan) Spec {
	return Spec{URL: p.URL, Name: p.Name, Parts: p.Connections, Size: p.Size, SHA256: p.SHA256}
}

func (e *Engine) approval(principal, key string, x Intent) ([]byte, error) {
	if !ticketFormat.MatchString(key) {
		return nil, api.UnknownOperation
	}
	if err := e.check(principal, x); err != nil {
		return nil, err
	}
	data, err := json.Marshal(x)
	if err != nil || len(data) > api.MaxDocument {
		return nil, api.Invalid
	}
	return data, nil
}

// Reserve binds a caller's durable ticket to an immutable intent. It never starts a job.
func (e *Engine) Reserve(principal, key string, x Intent) error {
	data, err := e.approval(principal, key, x)
	if err != nil {
		return err
	}
	return reserve(e.db, principal, key, data)
}

func reserve(db interface {
	QueryRow(string, ...any) *sql.Row
}, principal, key string, data []byte) error {
	var stored []byte
	err := db.QueryRow(`INSERT INTO operations(principal,ticket,id,intent,state)
 VALUES(?,?,?,?,'reserved') ON CONFLICT(principal,ticket) DO UPDATE SET ticket=excluded.ticket
 RETURNING intent`, principal, api.Sum([]byte(key)), rand.Text(), data).Scan(&stored)
	if err != nil {
		return ErrDisk
	}
	if !bytes.Equal(stored, data) {
		return api.Conflict
	}
	return nil
}

func (e *Engine) Accept(principal, key string, x Intent) (Receipt, error) {
	return e.accept(principal, key, x, 0, false, 0)
}

func (e *Engine) accept(principal, key string, x Intent, priority int, reserveNow bool, approveBy int64) (Receipt, error) {
	data, err := e.approval(principal, key, x)
	if err != nil {
		return Receipt{}, err
	}
	ticket := api.Sum([]byte(key))
	tx, err := e.beginWrite()
	if err != nil {
		return Receipt{}, ErrDisk
	}
	defer tx.Rollback()
	if reserveNow {
		if err := reserve(tx, principal, key, data); err != nil {
			return Receipt{}, err
		}
	}
	r, err := tx.Exec(`UPDATE operations SET state='accepted'
 WHERE principal=? AND ticket=? AND intent=? AND state='reserved'`, principal, ticket, data)
	if err != nil {
		return Receipt{}, ErrDisk
	}
	changed, err := r.RowsAffected()
	if err != nil {
		return Receipt{}, ErrDisk
	}
	var receipt Receipt
	var stored []byte
	err = tx.QueryRow("SELECT id,state,attempt,intent FROM operations WHERE principal=? AND ticket=?", principal, ticket).Scan(&receipt.ID, &receipt.State, &receipt.Attempt, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		return Receipt{}, api.UnknownOperation
	}
	if err != nil {
		return Receipt{}, ErrDisk
	}
	if !bytes.Equal(data, stored) {
		return Receipt{}, api.Conflict
	}
	if err := e.checkWith(tx, principal, x); err != nil {
		return Receipt{}, err
	}
	if changed == 1 && x.Plan != nil {
		spec := specFor(x.Plan)
		spec.Priority = priority
		if err = e.free(spec.Name); err != nil {
			return Receipt{}, err
		}
		spec.URL = acceptedPlan
		if err = enqueue(tx, receipt.ID, spec); err != nil {
			return Receipt{}, err
		}
	}
	now := time.Now().UnixMilli()
	if approveBy != 0 && now >= approveBy || x.Plan != nil && now >= x.Plan.ExpiresMS {
		return Receipt{}, api.Expired
	}
	if tx.Commit() != nil {
		return Receipt{}, ErrDisk
	}
	e.wake()
	return receipt, nil
}

func (t *transfer) authorize() (time.Time, error) {
	var data []byte
	var principal string
	if err := t.db.QueryRow("SELECT principal,intent FROM operations WHERE id=? AND state='accepted'", t.job.ID).Scan(&principal, &data); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, api.Denied
		}
		return time.Time{}, ErrDisk
	}
	x, err := api.Decode[Intent](data)
	if err != nil || x.Plan == nil {
		return time.Time{}, api.Invalid
	}
	if err = t.check(principal, x); err != nil {
		return time.Time{}, err
	}
	p := x.Plan
	if t.job.Name != p.Name || t.job.Parts != p.Connections || t.expected != p.SHA256 || (t.size == nil) != (p.Size == nil) || t.size != nil && *t.size != *p.Size {
		return time.Time{}, api.Conflict
	}
	t.client = network.Client(network.Policy{
		FixtureOrigin: t.opt.FixtureOrigin, FixtureRoots: t.opt.FixtureRoots, Origins: x.Manifest.Permissions.Origins, MaxConnections: min(t.opt.Connections, p.Connections),
		Reauthorize: func(u *url.URL) bool {
			if !x.Manifest.Permissions.Allows(u.String(), "download") || t.check(principal, x) != nil {
				return false
			}
			// A cancel or an update can commit during signature verification. Take one final snapshot.
			var state string
			var row *sql.Row
			if x.Trust != "" {
				row = t.db.QueryRow(`SELECT state FROM jobs JOIN installed ON slot=? AND CAST(sequence AS TEXT)=?
					WHERE id=?`, x.Manifest.ID, x.Manifest.Source.Revision, t.job.ID)
			} else {
				row = t.db.QueryRow("SELECT state FROM jobs WHERE id=?", t.job.ID)
			}
			return row.Scan(&state) == nil && state == "running" && time.Now().UnixMilli() < p.ExpiresMS
		},
	})
	t.raw = p.URL
	t.resume = p.Resume
	t.retries = min(t.retries, p.Retries)
	return time.UnixMilli(p.ExpiresMS), nil
}
