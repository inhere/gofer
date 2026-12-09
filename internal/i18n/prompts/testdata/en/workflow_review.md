Review the target below: list the problems you find one by one, each with file:line evidence; do not modify any files. When the target is a commit or a branch, read that version (for example `git show <commit>:<file>`), not just the current working tree.
If the working directory has a `.gofer/review-rules.yaml`, read it first: for every file you review, also read the rule documents whose path patterns match that file (all paths in it are relative to the directory that holds `.gofer/`) and check the file against them. Do not report what the project's compiler, linters or formatters already catch.

Review target: ${vars.task}
