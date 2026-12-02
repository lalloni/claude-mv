// Command spike is a test helper for internal/picker: it runs the real fzf
// picker over items read from a JSON file and prints the selected indexes as
// JSON on stdout. It is built and driven under a pseudo-terminal by
// fzf_pty_test.go and is not part of claude-mv.
package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"claude-mv/internal/picker"
)

func main() {
	// Helper mode: print the base64-decoded last argument (a PreviewCmd stand-in).
	if len(os.Args) > 2 && os.Args[1] == "__decode" {
		dec, err := base64.StdEncoding.DecodeString(os.Args[len(os.Args)-1])
		if err != nil {
			fmt.Println("DECODE-ERROR", err)
			return
		}
		fmt.Printf("DECODED<%s>\n", dec)
		return
	}
	multi := flag.Bool("multi", false, "multi-select")
	repeat := flag.Int("repeat", 1, "number of picks in this process")
	waitSignal := flag.Bool("wait-signal", false, "after picking, print READY on stderr and wait for a signal")
	lazy := flag.Bool("lazy-preview", false, "use PreviewCmd (this binary's __decode mode)")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: spike [-multi] [-repeat N] [-wait-signal] ITEMS.json")
		os.Exit(2)
	}
	data, err := os.ReadFile(flag.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	var items []picker.Item
	if err := json.Unmarshal(data, &items); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	p := picker.NewFzf()
	var previewCmd []string
	if *lazy {
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		previewCmd = []string{exe, "__decode", "it's a b"}
	}
	for range *repeat {
		sel, err := p.Pick(items, picker.Options{Prompt: "spike> ", Header: "SPIKE-HEADER", Multi: *multi, PreviewCmd: previewCmd})
		if errors.Is(err, picker.ErrAborted) {
			fmt.Fprintln(os.Stderr, "aborted")
			return
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(3)
		}
		out, _ := json.Marshal(sel)
		fmt.Println(string(out))
	}
	if *waitSignal {
		fmt.Fprintln(os.Stderr, "READY")
		time.Sleep(20 * time.Second)
		fmt.Fprintln(os.Stderr, "NO-SIGNAL")
		os.Exit(4)
	}
}
