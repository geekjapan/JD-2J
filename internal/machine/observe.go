package machine

import (
	"github.com/geekjapan/JD-2J/internal/observation"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"strconv"
)

func (e *State) observe(op string, x, y Value) (Value, error) {
	var v Value
	state := e.trace
	switch op {
	case "observe.text", "observe.optional", "observe.bool", "observe.i32", "observe.null", "observe.defect", "observe.npe":
		if state.Report.Scalar != nil {
			return v, api.Invalid
		}
		result := &observation.Scalar{Kind: "text", Value: x.S}
		switch {
		case op == "observe.bool":
			result.Kind, result.Value = "bool", strconv.FormatBool(x.N != 0)
		case op == "observe.i32":
			result.Kind, result.Value = "i32", strconv.FormatInt(x.N, 10)
		case op == "observe.npe":
			result.Kind = "null-receiver"
		case op == "observe.defect":
			result.Kind = "defect"
		case op == "observe.null" || x.Missing:
			result.Kind = "null"
		}
		state.Report.Scalar = result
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
	default:
		return v, api.Unsupported
	}
	return v, nil
}
