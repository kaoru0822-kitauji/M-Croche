package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/Mila/Holmes/internal/eval"
	"github.com/Mila/Holmes/internal/gate"
	"github.com/Mila/Holmes/internal/graph"
	"github.com/Mila/Holmes/internal/harness"
	"github.com/Mila/Holmes/internal/llm"
	"github.com/Mila/Holmes/internal/loop"
	"github.com/Mila/Holmes/internal/paper"
	"github.com/Mila/Holmes/internal/store"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: holmes review|stream|gate|eval [flags]")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	switch args[0] {
	case "review", "stream":
		var input string
		stream := args[0] == "stream"
		out := f.String("out", "", "run directory")
		reviewer := f.String("reviewer-model", "minimax-m4", "reviewer endpoint name")
		var evolver string
		var frozen bool
		block := 1
		if stream {
			f.StringVar(&input, "papers", "", "chronological collection directory")
			f.BoolVar(&frozen, "no-evolve", false, "keep the seed harness frozen")
			f.StringVar(&evolver, "evolver-model", "minimax-m4", "evolver endpoint name")
			f.IntVar(&block, "block-size", 1, "papers per update")
		} else {
			f.StringVar(&input, "paper", "", "paper directory")
		}
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if input == "" || *out == "" {
			return errors.New("input and --out required")
		}
		client, err := llm.New(*reviewer)
		if err != nil {
			return err
		}
		c := loop.Config{Root: *out, Block: block, Reviewer: client}
		if !stream {
			p, err := paper.Load(input)
			if err != nil {
				return err
			}
			return loop.Run(ctx, c, []paper.Bundle{p})
		}
		if !frozen {
			c.Evolver, err = llm.New(evolver)
			if err != nil {
				return err
			}
		}
		papers, err := loop.ReadPapers(input)
		if err != nil {
			return err
		}
		return loop.Run(ctx, c, papers)
	case "eval":
		root := f.String("run", "", "run directory")
		labels := f.String("labels", "", "isolated labels JSON")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if *root == "" || *labels == "" {
			return errors.New("--run and --labels required")
		}
		return eval.Score(*root, *labels)
	case "gate":
		root := f.String("run", "", "run directory")
		file := f.String("proposal", "", "proposal JSON")
		out := f.String("out", "", "standalone gate result directory")
		date := f.String("as-of", "", "submission date for graph verification")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if *root == "" || *file == "" || *out == "" {
			return errors.New("--run, --proposal and --out required")
		}
		var s loop.State
		if err := store.Read(filepath.Join(*root, "state.json"), &s); err != nil {
			return err
		}
		v, err := harness.Load(*root, s.Active)
		if err != nil {
			return err
		}
		var p gate.Proposal
		if err := store.Read(*file, &p); err != nil {
			return err
		}
		g, err := graph.Open(filepath.Join(*root, "graph"))
		if err != nil {
			return err
		}
		result := gate.Verify(ctx, v, p, g, *date)
		return store.JSON(filepath.Join(*out, "gate.json"), result)
	default:
		return errors.New("unknown command")
	}
}
