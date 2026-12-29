# Full manuscript smoke collection

These are complete source PDFs, with the original page order, captions, references, and appendices. The directory names are chronological. The dates below are public version dates used as conservative review cutoffs for those snapshots. Conference start dates stand in for private submission dates.

| Directory | Source | Pages | Cutoff | PDF SHA-256 |
| --- | --- | ---: | --- | --- |
| a | Kingma and Ba, [Adam, arXiv v8](https://arxiv.org/pdf/1412.6980v8) | 15 | 2015-07-23 | `60e7c0e1c49af5bb0c72a5ae15af6027baa113ae407c62bc7d2c507a08728138` |
| b | Nichol and Dhariwal, [Improved Denoising Diffusion Probabilistic Models, ICML 2021](https://proceedings.mlr.press/v139/nichol21a/nichol21a.pdf) | 10 | 2021-07-18 | `e365be4acbef22492cbe7c534019a025981cd88598c1e8e04f40d588f024d39d` |
| c | Liu et al., [A ConvNet for the 2020s, arXiv v1](https://arxiv.org/pdf/2201.03545v1) | 14 | 2022-01-10 | `d1d7a3bc34e584255fcf1407621d7de35d168e2c95cf69ace8b8cf5ba61499dc` |

The Python tree in `b/code` is the authors' [MIT-licensed reference implementation](https://github.com/openai/improved-diffusion/tree/e94489283bb876ac1477d5dd7709bbbd2d9902ce), commit `e94489283bb876ac1477d5dd7709bbbd2d9902ce` from March 2021. Only trailing blank lines in .gitignore, logger.py and unet.py were removed. It includes the training, evaluation and sampling modules. No model weights or training data are bundled. Manuscripts remain the work of their respective authors.

## Reproduction

Run from the repository root. Use Poppler's `pdftotext` and `pdftoppm` for stable line anchors. The reference extraction used Poppler 26.12.0. Other converters can give different line numbers. Omit the parser setting for automatic detection or choose `pymupdf4llm`, `marker` or `mineru`. The Python module and CLI converters are optional. Configure `"vision":true` on a compatible endpoint to enable PNG input or `false` to disable it. MiniMax-M4 defaults to enabled.

```sh
export MCROCHE_PDF_PARSER=pdftotext MCROCHE_REASONING_EFFORT=low
.local/bin/m-croche stream --papers testdata/real_smoke --out runs/real_smoke --block-size 2 --reviewer-model minimax-m4 --evolver-model minimax-m4
.local/bin/m-croche render --review runs/real_smoke/reviews/001-adam/review.json --out runs/real_smoke/report_001.md
.local/bin/m-croche sample --run runs/real_smoke --random 1 --disputed 1 --out runs/real_smoke/audit_queue.json
.local/bin/m-croche eval --run runs/real_smoke --labels testdata/real_labels.json
```

The queue has identifiers only. After independent review, repeat `sample` with `--expert annotations.json` to create `editor_report.md` beside the queue. The annotations are a JSON object keyed by sampled paper ID. Each value is an array of objects with `category`, `line` and `comment`. An empty array records an expert review without concerns. Omitted papers are pending. A category and line match is only a suggestion for the editor. Raw annotations never enter the evolution loop.
