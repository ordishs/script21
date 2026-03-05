// runarc compiles a .runar.ts contract source to ANF IR JSON.
// This is a dev-time tool (requires CGO); the output is committed to the repo
// and embedded in the runtime binary, which needs no CGO.
//
// Usage:
//
//	go run ./cmd/runarc BlackjackBet.runar.ts > game/blackjackbet_anf.json
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/icellan/runar/compilers/go/frontend"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: runarc <source.runar.ts>")
		os.Exit(1)
	}

	source, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "read: %v\n", err)
		os.Exit(1)
	}

	parseResult := frontend.ParseSource(source, os.Args[1])
	if len(parseResult.Errors) > 0 {
		fmt.Fprintf(os.Stderr, "parse errors:\n  %s\n", strings.Join(parseResult.Errors, "\n  "))
		os.Exit(1)
	}

	validResult := frontend.Validate(parseResult.Contract)
	if len(validResult.Errors) > 0 {
		fmt.Fprintf(os.Stderr, "validate errors:\n  %s\n", strings.Join(validResult.Errors, "\n  "))
		os.Exit(1)
	}

	tcResult := frontend.TypeCheck(parseResult.Contract)
	if len(tcResult.Errors) > 0 {
		fmt.Fprintf(os.Stderr, "typecheck errors:\n  %s\n", strings.Join(tcResult.Errors, "\n  "))
		os.Exit(1)
	}

	program := frontend.LowerToANF(parseResult.Contract)

	data, err := json.MarshalIndent(program, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "json: %v\n", err)
		os.Exit(1)
	}

	fmt.Println(string(data))
}
