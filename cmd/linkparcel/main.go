package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
)

type command struct {
	name    string
	summary string
	run     func(context.Context, io.Writer, io.Writer, []string) error
}

var commands = []command{
	{"assemble", "assemble text to an LPO1 object", assemble},
	{"object", "write an LPO1 object from its JSON representation", makeObject},
	{"pack", "pack objects into an indexed LPA1 archive", pack},
	{"extract", "extract and verify one archive member", extract},
	{"link", "resolve inputs and write an LPI1 image", link},
	{"rebase", "write an image relocated to another base", rebaseCmd},
	{"relocate", "alias for rebase", rebaseCmd},
	{"inspect", "inspect an object, archive or image", inspect},
	{"verify", "verify the stored structure and payload", verify},
	{"audit", "compare an image with its original link inputs", audit},
	{"map", "print the loaded address and provenance map", mapImage},
	{"diff", "compare two linked images", diffImages},
	{"disassemble", "decode instructions from a code segment", disassemble},
	{"explain", "show resolution candidates and relocation consumers", explain},
	{"listing", "show object-relative labels, instructions and references", listing},
	{"recipe", "build or audit a file-backed link recipe", recipe},
	{"run", "run an image in the bounded interpreter", run},
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	code := execute(ctx, os.Stdout, os.Stderr, os.Args[1:])
	cancel()
	os.Exit(code)
}

func execute(ctx context.Context, stdout, stderr io.Writer, args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprintln(stdout, "usage: linkparcel <command> [options]")
		for _, cmd := range commands {
			fmt.Fprintf(stdout, "  %-13s %s\n", cmd.name, cmd.summary)
		}
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	for _, cmd := range commands {
		if cmd.name != args[0] {
			continue
		}
		if err := cmd.run(ctx, stdout, stderr, args[1:]); err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", cmd.name, err)
			var code statusError
			if errors.As(err, &code) {
				return code.code
			}
			return 1
		}
		return 0
	}
	fmt.Fprintf(stderr, "unknown command %q\n", args[0])
	return 2
}

type statusError struct {
	code    int
	message string
}

func (e statusError) Error() string {
	return e.message
}
