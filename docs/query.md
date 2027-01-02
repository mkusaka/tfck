# Finding and changing code

A call of tfck says where to look, what to look for, and what to do with it:

```sh
tfck [PLACE...] [-p PATTERN | -k SELECTOR] [--level info|warn|error] [ACTION [--dry-run]]
```

```sh
tfck 'modules/app/**' -p 'instance_type = $TYPE'          # an ast-grep pattern in some files
tfck -k 'variable#region'                                 # a selector
tfck modules/app/main.tf:12:9                             # a position: the declaration of the name there
tfck -k 'variable#region' --level error                   # only the errors about it
tfck -p 'lookup($M, $K)' --rewrite '$M[$K]'
tfck -p 'variable $N { $$$ }' --rename 'app_$N' --dry-run
tfck modules/app -k 'variable:unused' --delete
tfck modules/app --move modules/service
```

## Places

A place is a directory with everything below it, a file, or a pattern with `*`, `**`, `?`, `[...]` and `{a,b}`. Quote patterns, so that tfck and not the shell expands them. The default is the current directory. Hidden directories and `node_modules` are left out unless named. A place without configuration is an error.

Places limit where code is searched, and which findings are shown. tfck still reads the whole Git repository that contains the places, or without one the current directory, to find callers and references. It analyzes each named directory as a root module, and all root modules that call a module in the places: those directories that no other directory calls.

A position `FILE:LINE:COLUMN`, as in the output of tfck, stands for the declaration of the name there, also in a called module, or for the block around it. Without a column the first text of the line counts.

## Output

Each line starts with `file:line:column` and a level. Lines and columns start at 1, columns count characters, and paths are relative to the current directory, or absolute if that is shorter.

| Level | Shows |
| --- | --- |
| `info` | The selected code, the symbols that it declares or refers to, [unused code](rules.md#unused-code), and everything below. Without a selection, all declarations |
| `warn` | Warnings, and each reason for deferred checks with its first place. `info` and JSON list every place |
| `error` | Errors |

The default is `info` with `-p`, `-k` or a position, and `warn` otherwise. The exit status does not depend on it. With a selection, tfck reports only findings about that code. For a declaration this includes the places that refer to it, such as an argument in a call whose value does not fit the variable.

A symbol comes with its position, `docs` (the description, or the comment above), type, default or value, the `url` of the documentation of a resource type or module in the public registry, and all references. If the match is a declaration or block, that is the symbol, otherwise every declaration that the code refers to. The argument of a module call leads to the variable in the module, and `module.app.id` to the output. Defaults and values of sensitive variables and outputs are left out of these fields, but the text of a match is always source code.

`--format json` adds the list `matches` to the [report](diagnostics.schema.json). Its items have the format of ast-grep: `text`, `range`, `file`, `lines` and `metaVariables`, with lines and columns from 0. `in`, the address of the block around the match, and `symbols` are additions.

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
| `:unused` | Variables, locals, data sources and outputs that have [no use](rules.md#unused-code), directly or through other modules |

Unlike esquery, there are no sibling combinators or `:nth-child`. As in esquery, `!=` also matches blocks without the argument. The words in brackets are always arguments: `[type=A]` is the `type` argument of a DNS record, while `[@type^=aws_]` is the resource type. A `dynamic` block answers to the name of the blocks it makes, with the arguments in its `content`. Nested blocks of JSON configuration are not listed.

## Suggestions

`--complete` takes unfinished code and lists what can follow, like completion in an editor:

```sh
tfck --complete 'resource "aws_sqs_'                                  # types
tfck --complete 'resource "aws_sqs_queue" "q" { '                     # arguments and blocks, required ones first
tfck --complete 'resource "aws_lambda_function" "f" { package_type = '  # values
tfck modules/app --complete 'locals { a = var.'                       # names, with type, description and position
tfck main.tf:12:3 --complete ''                                       # at a position in a file
```

Each line has the text, its type, what is known about it and where it is declared, separated by tabs. `--format json` prints a list with `text`, `detail`, `docs` and `declared`. Arguments and types come from the schemas that `tfck init` cached; permitted values, limits, defaults, replacements and arguments that exclude or need each other come from `--provider-source`. A module without a lockfile uses that of a root that calls it.

## Changes

Actions change the files at once, so commit before. `--dry-run` prints the changes instead, with exit status 1 if there are any.

- `--fix` applies [verified repairs](rules.md#automatic-fixes) for findings, and `--unsafe` includes opt-in rewrites.
- `--rewrite` (`-r`) replaces each match of `-p` with the text, in which placeholders stand for what they captured. It changes nothing if a file would no longer be valid HCL. Of nested matches it changes the outer one, so a second run can find more. ast-grep has the same option but needs `-U` to write.
- `--rename` gives one or more declarations a new name, with the placeholders of the pattern, or `$NAME` for the present name with a selector or position. It covers references, calls of the module and their outputs, variable files and `.tftest.hcl` files, and refuses names that are taken. Renaming a resource or a module call adds a `moved` block, because the next plan would otherwise destroy the object and create another. References in JSON files are updated, but a declaration in JSON cannot be renamed or deleted. Names inside strings and state addresses in scripts are not changed.
- `--delete` removes blocks and arguments with the comment above, and the blocks of override files that change them. A block of an override file goes together with the one it changes. The arguments and variable file entries that set a deleted variable go with it. If anything else still refers to a declaration, tfck lists those places and changes nothing. After the deletion of a resource the next plan destroys the object, unless a `removed` block says otherwise.
- `--move` is `mv` for the one place that also updates paths: the `source` of calls to and inside the moved module, and paths after `${path.module}/` in functions such as `file` and `templatefile`. A `.tf` file that stays in its directory needs none of that. Moving one to another module does not move the declarations that it uses.
