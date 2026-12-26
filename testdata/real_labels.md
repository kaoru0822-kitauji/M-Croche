# Scoring notes for the full manuscript smoke run

The single annotated target is the mathematical regret guarantee in Theorem 4.1 of the 2015 Adam manuscript, including its immediate consequence. Reddi, Kale and Kumar document the counterexample and the reasoning error in [On the Convergence of Adam and Beyond](https://arxiv.org/abs/1904.09237). This later analysis is evaluation evidence only. The reference line range in `real_labels.json` covers the theorem and corollary in the Poppler extraction. A separately anchored appendix critique can be relevant yet miss this strict range.

The two remaining papers have no annotated errors in this small test. The diffusion paper exercises repository inspection and the ConvNeXt paper serves as the figure and bibliography control. Empty annotations are not a certification of correctness. Scores measure category and line overlap only. There are no repeated error families to measure forgetting.

## Control selection

An initial run used Nazaret and Blei's [Variational Inference for Infinitely Deep Neural Networks](https://proceedings.mlr.press/v162/nazaret22a/nazaret22a.pdf) as the negative control. Manual inspection of Appendix A on page 12 confirmed an incorrect numerical inequality in the proof. The displayed power 0.96 raised to 70 is about 0.05741, above 0.05. This observation concerns a proof step, not the truth of the theorem. That manuscript cannot serve as an error-free control. The original unchanged scoring counted a false alarm on one of two unannotated papers. The replacement was chosen after that run, so this is an engineering smoke test and cannot be treated as a blind benchmark.
