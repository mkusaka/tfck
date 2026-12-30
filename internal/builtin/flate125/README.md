# DEFLATE writer for Terraform 1.15.0

Terraform 1.15.0 was built with Go 1.25.8. Go 1.27 changed the compressor's block selection. Gzip strings are observable Terraform values, including when used in hashes or instance keys. Matching decompressed text alone would miss these differences.

The five writer files are byte-for-byte copies of [Go 1.25.8 compress/flate](https://github.com/golang/go/tree/go1.25.8/src/compress/flate). The Go Authors' [BSD license](LICENSE) applies. The local adapter in `compat.go` supplies the two shared reader declarations needed to compile the writer. No reader is bundled. The parent package supplies RFC 1952 framing and Terraform's sync flush.

To verify from this directory, point `GO125_SRC` at a trusted checkout of the Go repository at tag `go1.25.8` and run:

```sh
set -eu
cmp LICENSE "$GO125_SRC/LICENSE"
for file in deflate.go deflatefast.go huffman_bit_writer.go huffman_code.go token.go; do
  cmp "$file" "$GO125_SRC/src/compress/flate/$file"
done
```

When changing the target Terraform release, check its build toolchain, review upstream writer fixes and compare encoded values with the new oracle. Keep upstream notices intact and ship this license in binary distributions. Run the parent package's offline tests and Terraform differential before updating fixtures. If the standard library again matches the target, prefer removing this copy.
