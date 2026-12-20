// Package compiler emits a reproducible pair of verified IR and DSL documents.
package compiler

import (
	"strconv"

	ir "github.com/geekjapan/JD-2J/pkg/pluginir"
	"github.com/geekjapan/JD-2J/runtime/dsl"
)

type Fold struct {
	At     ir.Position   `json:"at"`
	Inputs []ir.Position `json:"inputs"`
}
type Output struct {
	IR    []byte `json:"ir"`
	DSL   []byte `json:"dsl"`
	Folds []Fold `json:"folds"`
}

func Compile(data []byte) (Output, error) {
	p, err := dsl.Parse(data)
	if err != nil {
		return Output{}, err
	}
	var result Output
	for _, f := range p.Functions {
		fold(f.Body, &result.Folds)
	}
	result.IR, err = p.Canonical()
	if err != nil {
		return Output{}, err
	}
	result.DSL, err = dsl.Encode(p)
	if err != nil {
		return Output{}, err
	}
	load := dsl.Load
	if p.Schema == ir.ObservationVersion {
		load = dsl.LoadObservation
	} else if p.Schema == ir.FeatureVersion {
		load = dsl.LoadFeature
	}
	if _, err := load(result.DSL); err != nil {
		return Output{}, err
	}
	return result, nil
}

func fold(nodes []ir.Node, log *[]Fold) {
	for i := range nodes {
		n := &nodes[i]
		fold(n.Args, log)
		fold(n.Body, log)
		fold(n.Else, log)
		if n.Op != "multiply" {
			continue
		}
		a, b := n.Args[0], n.Args[1]
		if (a.Op != "i32" && a.Op != "i64") || (b.Op != "i32" && b.Op != "i64") {
			continue
		}
		x, _ := strconv.ParseInt(a.Text, 10, 64)
		y, _ := strconv.ParseInt(b.Text, 10, 64)
		product := x * y
		if n.Type == "i32" {
			product = int64(int32(product))
		}
		*log = append(*log, Fold{n.At, []ir.Position{a.At, b.At}})
		n.Op, n.Args, n.Text = n.Type, nil, strconv.FormatInt(product, 10)
	}
}
