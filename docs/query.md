# Finding, rewriting and renaming code

`tfck query` finds code in every module below a directory, without a provider, state or Terraform, and rewrites it. `tfck rename`, `tfck delete` and `tfck move` change declarations and paths together with everything that refers to them. The language server offers renames at a cursor and when files move. Run the commands at the root of a repository, since only modules below the given directory are searched and changed.

```sh
tfck query -p 'instance_type = $TYPE'                     # an ast-grep pattern
tfck query -k 'variable#region'                           # a selector
tfck query modules/app/main.tf:12:9 --info                # a position: the declaration of the name there
tfck query -p 'count = $_' --info                         # with the declarations it refers to: docs, type, who uses them
tfck query -p 'lookup($M, $K)' -r '$M[$K]' -U             # rewrite
tfck rename -p 'variable $N { $$$ }' -r 'app_$N' -U
tfck delete -k 'variable:unused' modules/app
tfck move modules/app modules/service -U
tfck diagnose live -k 'variable#region'                   # only the findings about it
```

All commands but `move` select code in one of three ways: a [pattern](#patterns) with `-p`, a [selector](#selectors) with `-k`, or a position `FILE:LINE:COLUMN` as in the output of tfck, with a path from the current directory. A position stands for the declaration of the name there, also in a called module, or for the block around it. Without a column the first text of the line counts.

Text output is `file:line:column` and the first line of the match. Lines and columns start at 1 and columns count characters. Exit status 1 means that nothing matched.

`--info` adds what is known about the symbols of a match. For a declaration or block that is the declaration itself, for other code every declaration that it refers to. The argument of a module call leads to the variable in the module, and `module.app.id` to the output. Each comes with its position, `docs` (the description, or the comment above), type, default or value, the `url` of the documentation of a resource type or module in the public registry, and all references. Defaults and values of sensitive variables and outputs are left out of these fields, but the text of a match is always source code.

`--json` prints the format of ast-grep, also as `--json=compact` and `--json=stream`: `text`, `range`, `file`, `lines` and `metaVariables`, with lines and columns from 0. It adds `in`, the address of the block around the match, and with `--info` a list `symbols` with `address`, `kind`, `name`, `module`, `file`, `line`, `column`, `end_line` (from 1), `docs`, `type`, `default`, `value`, `url` and `references`.

## Patterns

Patterns have the syntax of [ast-grep](https://ast-grep.github.io/guide/pattern-syntax.html): Terraform code with placeholders. A pattern is one block, one argument or one expression. Quote it with single quotes for the shell.

| Placeholder | Stands for |
| --- | --- |
| `$NAME` | One node: a value, a label, an argument name, a function name, or the body of a block. The same name twice requires the same text |
| `$$$`, `$$$ARGS` | Any number of nodes, also none: arguments, list and object items, or the content of a block |
| `$_`, `$_NAME` | One node that is not captured, so two of them can differ |

Names consist of capital letters, digits and `_`. Comments and layout play no role, but the order of arguments does. `$NAME` in place of a label captures it with its quotes, `"$NAME"` without.

```sh
-p 'resource "aws_instance" $NAME'                                # the block, whatever it contains
-p 'resource $TYPE $NAME { $$$ instance_type = "t3.micro" $$$ }'  # with that argument anywhere
-p 'ingress { $$$ cidr_blocks = [$$$, "0.0.0.0/0", $$$] $$$ }'
-p '$COND ? $X : $X'                                              # the same result either way
```

As in ast-grep, a pattern can leave out what follows in a block, in the arguments of a function or in a reference: `f(1)` also finds `f(1, 2)`, and `f($X)` captures all arguments. `--strictness relaxed` turns this off. A rewrite or deletion skips such matches and says so, because it would lose the rest; add `$$$` to include them.

Patterns that work in ast-grep find the same code here. Beyond that, `$$$` works in the body of a block, `$BODY` captures a whole body, expressions such as `var.size` can stand alone, and conditions and operators match reliably. Rules in YAML are not supported. JSON configuration is not searched by patterns.

## Selectors

Selectors find declarations and blocks by name, by the value of an argument or by use. They follow `-k`, which in ast-grep takes the names of syntax nodes in a similar form. They are a subset of [esquery](https://github.com/estools/esquery), which queries JavaScript syntax with CSS-like selectors. Quote them for the shell.

| Selector | Matches |
| --- | --- |
| `variable`, `output`, `local`, `resource`, `data`, `module`, `provider`, `ingress` | Blocks of that type, at any depth, and entries of `locals` |
| `aws_instance` | Resources and data sources of that type |
| `*` | Every block |
| `#web`, `aws_instance#web` | A name |
| `[count]` | Blocks that set an argument or contain a block of that name |
| `[size=3]`, `[size!=3]` | The value of an argument. A constant compares by value, anything else by its source text, such as `[count="var.n"]` |
| `[source^="./"]`, `[name$="-db"]`, `[ami*=ubuntu]` | Start, end or part of the text |
| `[instance_type=/^t[23]\\./]` | A regular expression, with `i` after it to ignore case |
| `[size>=10]` | Numbers, also with `>`, `<` and `<=` |
| `[tags.env=prod]`, `[root_block_device.encrypted=false]` | Object keys and nested blocks |
| `[@module="modules/app"]`, `[@file$=".tf.json"]` | Metadata: `@module`, `@file`, `@type`, `@name`, `@address` |
| `resource ingress`, `resource > ingress` | Nested blocks at any depth, or directly inside |
| `variable, output` | Either |
| `:not(...)`, `:is(...)`, `:has(...)` | Negation, alternatives, and blocks that contain a match |
| `:unused` | Declarations that nothing refers to, in their module or in a call below the directory. Outputs of a root module are always unused |

Unlike esquery, there are no sibling combinators or `:nth-child`. As in esquery, `!=` also matches blocks without the argument. The words in brackets are always arguments: `[type=A]` is the `type` argument of a DNS record, while `[@type^=aws_]` is the resource type. A `dynamic` block answers to the name of the blocks it makes, with the arguments in its `content`. Nested blocks of JSON configuration are not listed.

## Diagnosing a symbol

`tfck diagnose DIR` accepts `-p`, `-k` or a position as well. It checks the whole root module, but reports only findings inside the matching code. For a declaration this includes the places that refer to it, such as an argument in a call whose value does not fit the variable. The search covers the root module and the local modules that it calls. The exit status depends on the reported findings alone, and is 2 if nothing matches.

## Changes

All changes are printed first, with exit status 1. `-U` or `--update-all` applies them.

`tfck query -p ... -r ...` replaces each match with the text, in which placeholders stand for what they captured. It changes nothing if a file would no longer be valid HCL. Of nested matches it changes the outer one, so a second run can find more.

`tfck rename` takes one or more declarations. `-r` is the new name, with the placeholders of the pattern, or `$NAME` for the present name with a selector or position. It covers references, calls of the module and their outputs, variable files and `.tftest.hcl` files, and refuses names that are taken. Renaming a resource or a module call adds a `moved` block, because the next plan would otherwise destroy the object and create another. Names inside strings and in configuration outside the directory are not changed. State addresses in scripts are not either.

`tfck delete` removes blocks and arguments with the comment above a block or argument. If anything outside the deleted code still refers to a declaration, it lists those places and changes nothing. After the deletion of a resource the next plan destroys the object, unless a `removed` block says otherwise.

`tfck move` is `mv` that also updates paths: the `source` of calls to and inside the moved module, and paths after `${path.module}/` in functions such as `file` and `templatefile`. A `.tf` file that stays in its directory needs none of that. Moving one to another module does not move the declarations that it uses.
