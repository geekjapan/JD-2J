//go:build interface_probe

package main

import (
	"github.com/geekjapan/JD-2J/tests/ui/driver"
	"net/http"
	"os"
)

func assets() http.Handler {
	return driver.Assets(os.Getenv("JD2J_TEST_ORIGIN"), os.Getenv("JD2J_TEST_DIGEST"), os.Getenv("JD2J_TEST_MODE"))
}
