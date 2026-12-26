package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "usage: git-relay serve|pre-receive|sync|publisher|policy|status|switch")
	os.Exit(2)
}
