# Stage 2 smoke inputs

A converter yields one record per paper to `adapter.write_suite`. Each record contains id, submission_date, venue, title, manuscript, optional files (relative names mapped to text), and separate labels. The writer creates a fresh directory per paper and a sibling label file. Source annotations and provenance stay outside the review tree.

These are compact adaptations for exercising the pipeline. Dates are controlled ordering cutoffs, not verified submission dates. Claims are paraphrased and code files reproduce the relevant operation in isolation. Results do not measure performance on entire papers or establish misconduct.

| Bundle | Source and transformation |
| --- | --- |
| d01, d02 | [UKPLab SciCoQA](https://huggingface.co/datasets/UKPLab/scicoqa/tree/3ccd45dc5de772c3c82365c9ed47263aac2dd3c9), real records 7c8468c8 and 3f098eb0. Minimal Python reproductions of [MaskGIT](https://github.com/dome272/MaskGIT-pytorch/issues/14) and [Koopa](https://github.com/thuml/Koopa/issues/22) discrepancies. |
| d03, d04 | [Daniel Nichiata citation verification corpus](https://huggingface.co/datasets/danielnichiata/citation-verification-benchmark/tree/abd9fa77ce2e7a244c311d2fc910276c9ba37340), case-en-035-r1 and case-en-011-r1. Standalone references. The fabricated record has an incomplete DOI. That defect alone cannot prove nonexistence. |
| d05, d06 | [PaperConan demo generator](https://github.com/zixixr/paperconan/blob/8d116455b23e858651250d8ed23ba41c1a87ab0d/examples/make_demo_data.py), selected growth and calibration columns transcribed as CSV. Synthetic data. |
| d07 | [Metascience Observatory benchmark](https://github.com/The-Metascience-Observatory/metascience-observatory-rng-detector/blob/main/benchmark/make_positives.py), first twelve values from the Python Gaussian example, rounded to twelve decimals with a constructed measurement claim. |
| d08, d09, d10 | [Skepthical](https://github.com/inigozubeldia/skepthical-benchmark/tree/c82f204a4bbe580f80bb8b9f77cbb310385dbde6/data) v1 numerical and mathematical edits for [2604.20080](https://arxiv.org/abs/2604.20080) and [2607.13468](https://arxiv.org/abs/2607.13468), condensed with an additional corrected control. These are benchmark perturbations. |

The SciCoQA, citation verification and Skepthical records are adapted under [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/). The expert audit is a constructed example.
