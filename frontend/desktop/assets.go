//go:build !interface_probe

package main

import (
	"github.com/geekjapan/JD-2J/frontend/web"
	"net/http"
)

func assets() http.Handler { return web.Handler() }
