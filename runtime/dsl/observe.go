package dsl

import api "github.com/geekjapan/JD-2J/pkg/pluginapi"

func (e *execution) observe(op string, x, y value) (value, error) {
	var v value
	state := e.trace
	switch op {
	case "is.null":
		return boolean(x.missing), nil
	case "render":
		if x.missing {
			v.s = "null"
		} else {
			v.s = x.s
		}
	case "required":
		if x.missing {
			return v, api.Unsupported
		}
		v.s = x.s
	case "widen":
		v.n = x.n
	case "property.text":
		s, ok := state.Input.Text[x.s]
		v.s, v.missing = s, !ok
	case "property.long":
		n, ok := state.Input.Numbers[x.s]
		if !ok {
			n = y.n
		}
		v.n = n
	case "previous.name":
		v.missing = e.out.Metadata == nil || e.out.Metadata.Name == ""
		if !v.missing {
			v.s = e.out.Metadata.Name
		}
	case "previous.size":
		v.n = -1
		if e.out.Metadata != nil && e.out.Metadata.Size != nil {
			v.n = *e.out.Metadata.Size
		}
	case "normalized":
		v.s = e.out.URL
	case "normalize":
		e.out.URL = x.s
	case "exclusive":
		if state.Response.Status != 0 {
			return v, api.Unsupported
		}
		state.Report.Exclusive = true
	case "follow":
		state.Report.Follow = x.n != 0
	case "visit":
		if err := state.Visit(e.ctx, e.host, x.s); err != nil {
			return v, err
		}
		e.status, e.location = state.Response.Status, state.Response.Location
		if !e.memory.Charge(len(e.location)) {
			return v, api.Limit
		}
	case "redirect":
		if e.status == 0 {
			return v, api.Invalid
		}
		v.s, v.missing = e.location, e.location == ""
	case "candidate":
		return v, state.Candidate(x.s)
	case "available":
		state.Report.Available = true
	case "not.found":
		e.out.Status = "not-found"
		e.done = true
	case "temporary":
		if x.n < 0 {
			return v, api.Invalid
		}
		e.out.Status = "temporary"
		e.out.RetryAfterMS = x.n
		e.done = true
	default:
		return v, api.Unsupported
	}
	return v, nil
}
