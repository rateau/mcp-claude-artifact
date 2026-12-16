package main

import (
	"fmt"
	"os"
)

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		if err := runStdio(os.Stdin, os.Stdout, serverOptions{}); err != nil {
			fmt.Fprintf(os.Stderr, "mcp-claude-artifact: %s\n", err)
			os.Exit(1)
		}
		return
	}
	os.Exit(runCLI(args, os.Stdout, os.Stderr))
}
