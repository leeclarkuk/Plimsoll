// Command plimsoll checks that each Agent's real reach fits its declared
// intent.
//
//	plimsoll check -f ./manifests            # exit 2 if any Agent exceeds its intent
//	plimsoll check -f ./manifests -o json
//	plimsoll controller --in-cluster         # status controller and admission webhook
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/leeclarkuk/Plimsoll/internal/check"
	"github.com/leeclarkuk/Plimsoll/internal/load"
	"github.com/leeclarkuk/Plimsoll/internal/version"
)

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "controller" {
		return runController(args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "version" {
		fmt.Fprintln(stdout, version.String())
		return 0
	}
	if len(args) == 0 || args[0] != "check" {
		fmt.Fprintln(stderr, "usage:\n  plimsoll check -f <file|dir> [-f ...] [-n namespace] [-o text|json] [--max N]\n  plimsoll controller [--in-cluster | --kubeconfig F --context C] [--resync 30s] [--webhook-addr :9443] [--cert-dir /certs]\n  plimsoll version")
		return 1
	}
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var files multi
	fs.Var(&files, "f", "manifest file or directory (repeatable)")
	ns := fs.String("n", "default", "namespace for namespaced objects that have none")
	out := fs.String("o", "text", "output format: text or json")
	limit := fs.Int("max", 5, "violations shown per agent in text output (0 for all)")
	if err := fs.Parse(args[1:]); err != nil {
		return 1
	}
	in, err := load.Files(files, *ns)
	if err != nil {
		fmt.Fprintln(stderr, "plimsoll:", err)
		return 1
	}
	rep := check.Run(in)
	switch *out {
	case "json":
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintln(stderr, "plimsoll:", err)
			return 1
		}
	case "text":
		text(stdout, stderr, rep, *limit)
	default:
		fmt.Fprintf(stderr, "plimsoll: unknown output %q\n", *out)
		return 1
	}
	if rep.Failed() {
		return 2
	}
	return 0
}

func text(w, ew io.Writer, rep *check.Report, limit int) {
	for _, wn := range rep.Warnings {
		fmt.Fprintln(ew, "warning:", wn)
	}
	if len(rep.Agents) == 0 {
		fmt.Fprintln(w, "no Agents found")
		return
	}
	for _, a := range rep.Agents {
		if a.WithinIntent {
			fmt.Fprintf(w, "✓ %s is within its intent (acts as %s)\n", a.Agent, strings.Join(a.Identities, ", "))
			continue
		}
		fmt.Fprintf(w, "✗ %s exceeds its intent", a.Agent)
		if a.Intent != "" {
			fmt.Fprintf(w, " %q", a.Intent)
		}
		fmt.Fprintf(w, ": %d violation(s)\n", len(a.Violations))
		for i, v := range a.Violations {
			if limit > 0 && i == limit {
				fmt.Fprintf(w, "    … and %d more (use --max 0 or -o json)\n", len(a.Violations)-limit)
				break
			}
			where := "k8s"
			if v.Target == "aws" {
				where = "AWS"
			}
			if v.Kind == "Unresolved" {
				fmt.Fprintf(w, "  %-10s %-3s %s\n                 at  %s\n", v.Kind, where, v.Summary, v.Path)
				continue
			}
			fmt.Fprintf(w, "  %-10s %-3s can reach %s\n                 via %s\n", v.Kind, where, v.Summary, v.Path)
		}
	}
}
