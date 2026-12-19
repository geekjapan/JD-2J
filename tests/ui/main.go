//go:build interface_probe

package main

import (
	"context"
	"fmt"
	"github.com/geekjapan/JD-2J/internal/console"
	"github.com/geekjapan/JD-2J/tests/ui/driver"
	"os"
	"regexp"
)

func main() {
	if len(os.Args) != 5 || !regexp.MustCompile(`^http://127\.0\.0\.1:[0-9]{1,5}$`).MatchString(os.Args[2]) {
		os.Exit(2)
	}
	handler := driver.Assets(os.Args[2], os.Args[3], os.Args[4])
	if err := console.Run(context.Background(), []string{"-dir", os.Args[1]}, os.Stdin, os.Stdout, handler, os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
