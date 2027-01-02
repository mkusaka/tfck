# Ways to find mistakes in tfck

What worked while developing tfck, and why, so that the next problem gets the method that fits it. The bugs are in the [list of false alarms](false-alarms.md), the measurements in the [trials](trials.md).

Each method needs material and a judge that knows the right answer. Real code is the better material: most of the false alarms on the list came from published modules, examples and documentation, and few from generated code alone. A judge that nobody has to write is the better judge.

| Question | Method | Judge |
| --- | --- | --- |
| Is valid code rejected because one check does not know a form of it? | [Write published modules in another form](#write-published-modules-in-another-form) | The same module before |
| Does a built-in function or a limit differ from the original? | [Ask the original](#ask-the-original) | Terraform, or the provider |
| Which mistakes are missed? | [Put mistakes into valid modules](#put-mistakes-into-valid-modules) | `terraform validate`, or an isolated plan |
| Is "always fails" true? | [Give inputs to an analysis that had none](#give-inputs-to-an-analysis-that-had-none) | The same module with values |
| Would a stronger analysis find more? | [Measure the ceiling first](#measure-the-ceiling-first) | The same |
| Which decisions does no test notice? | [Break tfck](#break-tfck) | The tests |
| Does a change do harm? | Compare the findings on public modules before and after | The findings before |
| Does a small decision hold for all values? | [Proofs](../internal/provider/README.md#proof-reproducibility) | The prover |

## Write published modules in another form

Two forms of one module that mean the same must get the same findings. If they differ, one of them is wrong, without asking anyone which. That fits the most common cause of false alarms: one check that does not know a second form of the same code.

`internal/crosscheck` has the rewrites: parentheses, the long form of references, JSON, other files and their order, other spellings of strings, comments, and values moved to `locals`. Generated code passed them in CI. Applied to 684 directories of published modules, they found three false alarms in a day. A `dynamic` block in JSON with an iterator named `resource` was rejected: the module for EKS has one, and the generator never made one. `"default": "a ${b}"` in JSON was rejected, although it is plain text there. And `-(1)` got a warning about lost digits. `scripts/rewrites.sh` repeats this for each push, on other directories each time.

A new rewrite tests all checks at once. First prove that it keeps the meaning:

- Most differences in the first runs were mistakes of the rewrite. `actions` is a list of bare words in `action_trigger` and an ordinary argument in a policy, and `egress` can be written as a block, but not in JSON.
- A value moved from a resource with `count` to `locals` is evaluated even if there is no instance. tfck reported 43 modules, and was right about them.

Reduce a difference to a few lines automatically, and then run Terraform on both forms.

## Ask the original

Generate calls of each built-in function, evaluate them with `terraform console`, and compare. This found `coalesce` with mixed collections, an unfinished pattern in `fileset`, and extra zeros in IPv6 networks. For limits read from the source of a provider, `scripts/oracle.sh` starts the provider and asks it about a value on each side of every limit. Generated validators are compiled and run, and compared with what tfck reads from their source.

Know what the judge looks at. `terraform validate` takes every input variable for unknown, and the value of `each.value` for anything. It accepts more on purpose, because the plan knows more:

- An error of `validate` that tfck does not report is a miss.
- An error of tfck that `validate` accepts proves nothing. Only a plan can refute it, with inputs that reach the code.

A plan must not reach a cloud. Mock providers in `terraform test` do not replace those that a module configures by itself or that the root does not name. Remove credentials and block the network first.

## Put mistakes into valid modules

Change one name, value or line in a module that Terraform accepts, and compare the errors. This measures misses, and the mistakes that Terraform finds and tfck does not are a list of work. The examples in the documentation of providers are good material as well: thousands of short configurations, which also contain real mistakes.

## Give inputs to an analysis that had none

Without inputs tfck claims that something always fails, or can fail. So generate inputs that fit the types and validations of a module, and look whether the claim holds. 59 claims in 17 published modules did not hold for all inputs. Those that were read were mistakes in code that only some inputs reach, such as `object != null ? object : []`. Look at the address of a finding: an example in the same repository can pass the bad value, and then the finding is not about the defaults.

## Measure the ceiling first

Before building something large, ask what a perfect version would add. Analyzing 684 directories with 16 generated inputs each, 11,000 runs, showed what an engine for all combinations of inputs could add: 99% of 200 failures needed at most two optional inputs. tfck already tries inputs one by one, and a caller's values are checked anyway, so the engine was not built. Other ideas ended the same way in an hour:

- Taking the registry address of a repository's own module for the code beside it: no fewer unchecked parts, and hundreds of false errors, since the published version differs.
- Reading variable files in other directories: many are parts of a set, and alone they look incomplete.
- Reading the limits in the source of a provider to check its documentation: 30 more errors in two of eight providers.

Write down the number that decided, or the idea comes back.

## Break tfck

`scripts/mutate.sh` changes one decision at a time in small packages, and a test must fail. Changes that nobody notices point to untested behavior, and several false alarms were found by asking what such a decision is for. If a change has no effect at all, the code is often not needed.

Random files and requests find crashes, hangs and edits that break a configuration. They say nothing about false alarms. Proofs cover all values of a small decision, but not a wrong belief about Terraform, which would be in the specification too.

## Rules that save time

- Run a doubtful claim about Terraform instead of remembering it, and read its source for the reason.
- Look first for the place where all checks read the code, and only then at the check that complained.
- Extend the generator or the list of modules with each bug that it could not have found.
- Pin modules by commit, choose others by the seed of the run, and print the seed.
- Count how often a pattern occurs in public modules before supporting it.
