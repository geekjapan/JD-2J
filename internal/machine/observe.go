package machine

import api "github.com/geekjapan/JD-2J/pkg/pluginapi"

func (e *State) observe(op string, x, y Value) (Value, error) {
	var v Value
	state := e.trace
	switch op {
	case "is.null":
		return boolean(x.Missing), nil
	case "render":
		if x.Missing {
			v.S = "null"
		} else {
			v.S = x.S
		}
	case "required":
		if x.Missing {
			return v, api.Unsupported
		}
		v.S = x.S
	case "widen":
		v.N = x.N
	case "property.text":
		s, ok := state.Input.Text[x.S]
		v.S, v.Missing = s, !ok
	case "property.long":
		n, ok := state.Input.Numbers[x.S]
		if !ok {
			n = y.N
		}
		v.N = n
	case "previous.name":
		v.Missing = e.out.Metadata == nil || e.out.Metadata.Name == ""
		if !v.Missing {
			v.S = e.out.Metadata.Name
		}
	case "previous.size":
		v.N = -1
		if e.out.Metadata != nil && e.out.Metadata.Size != nil {
			v.N = *e.out.Metadata.Size
		}
	case "normalized":
		v.S = e.out.URL
	case "normalize":
		e.out.URL = x.S
	case "exclusive":
		if state.Response.Status != 0 {
			return v, api.Unsupported
		}
		state.Report.Exclusive = true
	case "follow":
		state.Report.Follow = x.N != 0
	case "visit":
		if err := state.Visit(e.ctx, e.host, x.S); err != nil {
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
		v.S, v.Missing = e.location, e.location == ""
	case "candidate":
		return v, state.Candidate(x.S)
	case "available":
		state.Report.Available = true
	case "not.found":
		e.out.Status = "not-found"
		e.Done = true
	case "temporary":
		if x.N < 0 {
			return v, api.Invalid
		}
		e.out.Status = "temporary"
		e.out.RetryAfterMS = x.N
		e.Done = true
	default:
		return v, api.Unsupported
	}
	return v, nil
}
