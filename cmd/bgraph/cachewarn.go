package main

import (
	"fmt"
	"io"

	"github.com/qxbao/bgraph"
)

// closeIndex closes ix, then prints the warnings of its durable cache (fallback to an in-memory cache, corrupt store
// replaced...) to stderr. They never change a result, but without them a CI run that silently re-scans everything looks fine.
func closeIndex(ix *bgraph.Index, stderr io.Writer) {
	ix.Close()
	printCacheWarnings(stderr, ix)
}

func printCacheWarnings(stderr io.Writer, ix *bgraph.Index) {
	for _, w := range ix.Warnings() {
		fmt.Fprintln(stderr, "warning:", w)
	}
}
