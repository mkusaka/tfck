package main

import (
	"io"
	"os"
	"path/filepath"
	"slices"
)

// runIn runs tfck DIR ... from inside DIR, so that the output does not depend
// on where the test lies.
func runIn(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		return run(args, out, errOut)
	}
	info, err := os.Stat(args[0])
	if err != nil || !info.IsDir() {
		return run(args, out, errOut)
	}
	dir, args := args[0], slices.Clone(args[1:])
	for i, arg := range args {
		if _, err := os.Stat(arg); err == nil {
			args[i], _ = filepath.Abs(arg)
		}
	}
	back, err := os.Getwd()
	if err != nil || os.Chdir(dir) != nil {
		panic("cannot change the directory")
	}
	defer os.Chdir(back)
	return run(args, out, errOut)
}
