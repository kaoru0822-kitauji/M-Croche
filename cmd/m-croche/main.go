package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Mila/M-Croche/internal/eval"
	"github.com/Mila/M-Croche/internal/gate"
	"github.com/Mila/M-Croche/internal/graph"
	"github.com/Mila/M-Croche/internal/harness"
	"github.com/Mila/M-Croche/internal/llm"
	"github.com/Mila/M-Croche/internal/loop"
	"github.com/Mila/M-Croche/internal/paper"
	"github.com/Mila/M-Croche/internal/review"
	"github.com/Mila/M-Croche/internal/store"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: m-croche review|stream|gate|eval|audit|render|sample|rank|rebuttal|export-checks [flags]")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	var effort string
	parseModelFlags := func() error {
		f.StringVar(&effort, "reasoning-effort", os.Getenv("MCROCHE_REASONING_EFFORT"), "reasoning depth: low, medium or high")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if effort != "" && !llm.ValidEffort(effort) {
			return errors.New("--reasoning-effort must be low, medium or high")
		}
		return nil
	}
	clientFor := func(name, vision string) (*llm.Client, error) {
		c, err := llm.NewReviewer(name, vision)
		if err != nil {
			return nil, err
		}
		c.Effort = effort
		return c, nil
	}
	switch args[0] {
	case "review", "stream":
		var input string
		stream := args[0] == "stream"
		fieldGraph := f.Bool("l3-field-graph", false, "include dated FieldGraph relations in synthesis")
		budget := f.String("budget", "", "per-paper YAML review budget")
		spec := f.String("panel-models", "", "comma-separated role=model[@effort] assignments for claimmap,proof,methodology,code,literature,verifier,synthesis")
		offline := f.Bool("offline", false, "use only local literature and cached prior papers")
		out := f.String("out", "", "run directory")
		reviewer := f.String("reviewer-model", "minimax-m4", "reviewer endpoint name")
		vision := f.String("vision", "auto", "figure inspection: auto (endpoint setting, defaults on), on or off")
		var evolver string
		var frozen, ungated, graphOnly, harnessOnly bool
		fromVersion := f.String("from-version", "", "published harness directory to import as v0")
		block := 1
		if stream {
			f.StringVar(&input, "papers", "", "chronological collection directory")
			f.BoolVar(&graphOnly, "graph-only", false, "update only verified graph edges")
			f.BoolVar(&harnessOnly, "harness-only", false, "update only harness checks and rules")
			f.BoolVar(&ungated, "no-gate", false, "skip adoption tests (sandbox and input validation remain enforced)")
			f.BoolVar(&frozen, "no-evolve", false, "keep the seed harness frozen")
			f.StringVar(&evolver, "evolver-model", "minimax-m4", "evolver endpoint name")
			f.IntVar(&block, "block-size", 1, "papers per update")
		} else {
			f.StringVar(&input, "paper", "", "paper directory")
		}
		if err := parseModelFlags(); err != nil {
			return err
		}
		if input == "" || *out == "" {
			return errors.New("input and --out required")
		}
		if frozen && (ungated || graphOnly || harnessOnly) || graphOnly && harnessOnly {
			return errors.New("incompatible stream controls")
		}
		client, err := clientFor(*reviewer, *vision)
		if err != nil {
			return err
		}
		members, err := review.NewPanel(*spec, *vision, effort)
		if err != nil {
			return err
		}
		opts := review.Options{Panel: members, Settings: review.Settings{FieldGraph: *fieldGraph}}
		if *budget != "" {
			opts.Budget, err = review.LoadBudget(*budget)
			if err != nil {
				return err
			}
		}
		c := loop.Config{Stream: stream, Review: opts, Offline: *offline, GraphOnly: graphOnly, HarnessOnly: harnessOnly, FromVersion: *fromVersion, Ungated: ungated, Root: *out, Block: block, Reviewer: client}
		if !stream {
			p, err := paper.Load(input)
			if err != nil {
				return err
			}
			return loop.Run(ctx, c, []paper.Bundle{p})
		}
		if !frozen && !graphOnly {
			c.Evolver, err = clientFor(evolver, "auto")
			if err != nil {
				return err
			}
		}
		papers, err := loop.ReadPapers(input)
		if err != nil {
			return err
		}
		return loop.Run(ctx, c, papers)
	case "export-checks":
		from := f.String("from", "", "source version directory")
		out := f.String("out", "", "destination run directory")
		selected := f.String("ids", "", "comma-separated active IDs (default all active)")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if *from == "" || *out == "" {
			return errors.New("--from and --out required")
		}
		var ids []string
		if *selected != "" {
			ids = strings.Split(*selected, ",")
		}
		return harness.Export(*from, *out, ids)
	case "rank", "rebuttal":
		version := f.String("from-version", "", "rebuttal harness version directory")
		name := f.String("reviewer-model", "minimax-m4", "judge model")
		out := f.String("out", "", "output directory (rebuttal) or JSON file (rank)")
		paths := f.String("reviews", "", "comma-separated frozen review directories")
		path := f.String("review", "", "frozen review JSON")
		dir := f.String("paper", "", "current paper directory")
		reply := f.String("rebuttal", "", "response text file")
		if err := parseModelFlags(); err != nil {
			return err
		}
		if *out == "" {
			return errors.New("--out required")
		}
		c, err := clientFor(*name, "auto")
		if err != nil {
			return err
		}
		if args[0] == "rank" {
			var reviews []review.Artifact
			for _, d := range strings.Split(*paths, ",") {
				var a review.Artifact
				if err := store.Read(filepath.Join(d, "review.json"), &a); err != nil {
					return err
				}
				reviews = append(reviews, a)
			}
			ranks, err := review.Rank(ctx, c, reviews)
			if err != nil {
				return err
			}
			return store.JSON(*out, ranks)
		}
		if *dir == "" || *path == "" || *reply == "" {
			return errors.New("--paper, --review and --rebuttal required")
		}
		var a review.Artifact
		if err := store.Read(*path, &a); err != nil {
			return err
		}
		p, err := paper.Load(*dir)
		if err != nil {
			return err
		}
		text, err := os.ReadFile(*reply)
		if err != nil {
			return err
		}
		var v harness.Version
		if *version != "" {
			v, err = harness.LoadDir(*version)
			if err != nil {
				return err
			}
		}
		result, err := review.Rebuttal(ctx, c, a, p, string(text), v)
		if err != nil {
			return err
		}
		return store.JSON(filepath.Join(*out, "rebuttal.json"), result)
	case "render":
		path := f.String("review", "", "frozen review.json")
		out := f.String("out", "", "Markdown path")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		return render(*path, *out)
	case "sample":
		root := f.String("run", "", "stream directory")
		out := f.String("out", "", "queue path")
		k := f.Int("random", 1, "number sampled uniformly")
		m := f.Int("disputed", 1, "additional disputed reviews")
		expert := f.String("expert", "", "annotations by paper ID, each an array of category, line, comment objects")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		return sample(*root, *out, *expert, *k, *m)
	case "audit":
		root := f.String("run", "", "run directory")
		expert := f.String("expert", "", "expert audit JSON")
		queue := f.Bool("defer", false, "queue a correction for the next stream boundary")
		reviewer := f.String("reviewer-model", "minimax-m4", "paired reviewer model")
		vision := f.String("vision", "auto", "figure inspection: auto (endpoint setting, defaults on), on or off")
		evolver := f.String("evolver-model", "minimax-m4", "evolver model")
		if err := parseModelFlags(); err != nil {
			return err
		}
		if *root == "" || *expert == "" {
			return errors.New("--run and --expert required")
		}
		if *queue {
			return loop.QueueAudit(*root, *expert)
		}
		rc, err := clientFor(*reviewer, *vision)
		if err != nil {
			return err
		}
		ec, err := clientFor(*evolver, "auto")
		if err != nil {
			return err
		}
		return loop.Audit(ctx, loop.Config{Root: *root, Reviewer: rc, Evolver: ec}, *expert)
	case "eval":
		report := f.Bool("stream-report", false, "report frozen decisions, gated comparisons and elapsed costs without labels")
		venues := f.String("venue-invariance", "", "two comma-separated run directories")
		compare := f.String("compare", "", "comma-separated runs")
		root := f.String("run", "", "run directory")
		labels := f.String("labels", "", "isolated labels JSON")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if *report {
			if *root == "" || *labels != "" || *compare != "" || *venues != "" {
				return errors.New("--stream-report requires --run alone")
			}
			return eval.StreamReport(*root)
		}
		if *venues != "" {
			return eval.VenueInvariance(os.Stdout, strings.Split(*venues, ","), *labels)
		}
		if *compare != "" {
			if *labels == "" || *root != "" {
				return errors.New("--compare requires --labels and excludes --run")
			}
			return eval.Compare(os.Stdout, strings.Split(*compare, ","), *labels)
		}
		if *root == "" || *labels == "" {
			return errors.New("--run and --labels required")
		}
		return eval.Score(*root, *labels)
	case "gate":
		root := f.String("run", "", "run directory")
		file := f.String("proposal", "", "proposal JSON")
		out := f.String("out", "", "standalone gate result directory")
		reviewer := f.String("reviewer-model", "minimax-m4", "paired reviewer model")
		date := f.String("as-of", "", "submission date for graph verification")
		if err := parseModelFlags(); err != nil {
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
		model, err := clientFor(*reviewer, "auto")
		if err != nil {
			return err
		}
		p.Plan.Review = s.Settings
		result, err := gate.Evaluate(ctx, v, p, g, *date, model, s.Round, false)
		if err != nil {
			return err
		}
		return store.JSON(filepath.Join(*out, "gate.json"), result)
	default:
		return errors.New("unknown command")
	}
}
