# Finding and renaming symbols

`tfck query` finds declarations and nested blocks in every module below a directory, without a provider, state or Terraform. `tfck rename` and `tfck move` change names and paths together with everything that refers to them. The language server offers the same operations at a cursor. Run the commands at the root of a repository, since only modules below the given directory are searched and changed.

```sh
tfck query 'variable#region' --refs           # where it is declared, its docs, and who uses it
tfck query 'aws_instance:not([metadata_options])'
tfck query '*:unused' live --format json
tfck rename 'variable#region' aws_region --write
tfck move modules/app modules/service --write
```

Text output starts each match with `file:line:column address`. Lines and columns start at 1 and columns count characters. JSON output is a list with `address`, `kind`, `name`, `module`, `file`, `line`, `column`, `end_line`, `docs`, `type`, `default`, `value`, `url`, and with the options `references` and `source`. `docs` is the description, or the comment above the block. `url` leads to the documentation of a resource type or module in the public registry. Defaults and values of sensitive variables and outputs are left out. Exit status 1 means that nothing matched.

## Selectors

Selectors are a subset of [esquery](https://github.com/estools/esquery), which queries JavaScript syntax with CSS-like selectors. Quote them for the shell.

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

Instead of a selector, `query` and `rename` accept a position, `modules/app/main.tf:12:9`. It leads to the declaration of the name there, also into a called module, or to the block around it. Without a column the first text of the line counts.

Selectors find declarations. To search or rewrite syntax, use [ast-grep](https://ast-grep.github.io), which supports HCL, and pass its positions on:

```sh
ast-grep run -l hcl -p 'instance_type = $TYPE'
ast-grep run -l hcl -p 'instance_type = "t3.micro"' -r 'instance_type = "t3.small"'
tfck query modules/app/main.tf:16 --refs      # the resource around a match and who refers to it
```

ast-grep sees one file at a time and no meaning: it does not know which module a `source` calls, whether a variable is used, or that a renamed resource needs a `moved` block.

Unlike esquery, there are no sibling combinators or `:nth-child`. As in esquery, `!=` also matches blocks without the argument. The words in brackets are always arguments: `[type=A]` is the `type` argument of a DNS record, while `[@type^=aws_]` is the resource type. A `dynamic` block answers to the name of the blocks it makes, with the arguments in its `content`. Nested blocks of JSON configuration are not listed.

## Changes

`tfck rename` needs a selector with exactly one match and prints the edits unless `--write` is given. It covers references, calls of the module and their outputs, variable files and `.tftest.hcl` files. Renaming a resource or a module call adds a `moved` block, because the next plan would otherwise destroy the object and create another. Names inside strings and in configuration outside the directory are not changed. State addresses in scripts are not either.

`tfck move` updates local module sources, and paths after `${path.module}/` in functions such as `file` and `templatefile`, before it moves the file or directory.
