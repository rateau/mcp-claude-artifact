package main

import (
	"fmt"
	"os"
)

func main() {
	if err := runStdio(os.Stdin, os.Stdout, serverOptions{}); err != nil {
		fmt.Fprintf(os.Stderr, "mcp-claude-artifact: %s\n", err)
		os.Exit(1)
	}
}
