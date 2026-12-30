# Git workflow

- Enable the repository hooks in each clone with `git config --local core.hooksPath .githooks`.
- Make changes on a feature branch, push that branch, and open a pull request targeting `main`. Never push directly to remote `main`, force-push it, or delete it.
- Never bypass or disable the pre-push hook without explicit user authorization. This includes using `--no-verify`, overriding `core.hooksPath`, or removing the hook's executable bit.
