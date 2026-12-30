package builtin

import (
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/zclconf/go-cty/cty"
	"golang.org/x/text/encoding/ianaindex"
)

var b64 = base64.StdEncoding

func digest(name string, data []byte) string {
	var result []byte
	switch strings.TrimPrefix(name, "base64") {
	case "md5":
		v := md5.Sum(data)
		result = v[:]
	case "sha1":
		v := sha1.Sum(data)
		result = v[:]
	case "sha256":
		v := sha256.Sum256(data)
		result = v[:]
	case "sha512":
		v := sha512.Sum512(data)
		result = v[:]
	default:
		return b64.EncodeToString(data)
	}
	if strings.HasPrefix(name, "base64") {
		return b64.EncodeToString(result)
	}
	return hex.EncodeToString(result)
}
func encodings(m map[string]fn) {
	for _, name := range []string{"md5", "sha1", "sha256", "sha512", "base64sha256", "base64sha512", "base64encode"} {
		m[name] = unary(func(x string) string { return digest(name, []byte(x)) })
	}
	m["urlencode"] = unary(url.QueryEscape)
	m["base64gzip"] = unary(func(x string) string {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		w.Write([]byte(x))
		w.Flush() // Match the explicit flush in Terraform base64gzip.
		w.Close()
		return b64.EncodeToString(b.Bytes())
	})
	m["base64decode"] = fixed(str, func(a []value) (value, error) {
		b, e := b64.DecodeString(a[0].AsString())
		if e != nil || !utf8.Valid(b) {
			return cty.NilVal, invalid
		}
		return cty.StringVal(string(b)), nil
	}, str)
	for _, name := range []string{"textdecodebase64", "textencodebase64"} {
		m[name] = fixed(str, func(a []value) (value, error) {
			enc, e := ianaindex.IANA.Encoding(a[1].AsString())
			if e != nil || enc == nil {
				return cty.NilVal, invalid
			}
			x := a[0].AsString()
			if name == "textencodebase64" {
				b, e := enc.NewEncoder().Bytes([]byte(x))
				if e != nil {
					return cty.NilVal, invalid
				}
				return cty.StringVal(b64.EncodeToString(b)), nil
			}
			b, e := b64.DecodeString(x)
			if e != nil {
				return cty.NilVal, invalid
			}
			b, e = enc.NewDecoder().Bytes(b)
			if e != nil || bytes.ContainsRune(b, utf8.RuneError) {
				return cty.NilVal, invalid
			}
			return cty.StringVal(string(b)), nil
		}, str, str)
	}
	m["uuidv5"] = fixed(str, uuidV5, str, str)
}
func uuidV5(a []value) (value, error) {
	ns := a[0].AsString()
	switch ns {
	case "dns", "url", "oid", "x500":
		ns = "6ba7b81" + map[string]string{"dns": "0", "url": "1", "oid": "2", "x500": "4"}[ns] + "-9dad-11d1-80b4-00c04fd430c8"
	}
	b, e := hex.DecodeString(strings.ReplaceAll(ns, "-", ""))
	if e != nil || len(b) != 16 {
		return cty.NilVal, invalid
	}
	sum := sha1.Sum(append(b, a[1].AsString()...))
	sum[6] = sum[6]&15 | 80
	sum[8] = sum[8]&63 | 128
	return cty.StringVal(fmt.Sprintf("%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])), nil
}
