//go:build !linux

package download

import "os"

func skipAtime(*os.Root) {}
func keepAtime(*os.File) {}
