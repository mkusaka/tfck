package builtin

import (
	"bytes"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"net/url"
	"strings"
	"unicode/utf8"

	flate125 "github.com/mkusaka/tfck/internal/builtin/flate125"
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
	m["base64gzip"] = fixed(str, func(a []value) (value, error) {
		// Terraform 1.15 uses Go 1.25 DEFLATE blocks and an explicit sync
		// flush. Use a fixed RFC 1952 header (MTIME=0, OS=unknown).
		raw := []byte(a[0].AsString())
		var b bytes.Buffer
		b.Write([]byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 255})
		w, err := flate125.NewWriter(&b, flate125.DefaultCompression)
		if err != nil {
			return cty.NilVal, err
		}
		if _, err = w.Write(raw); err != nil {
			return cty.NilVal, err
		}
		if err = w.Flush(); err != nil {
			return cty.NilVal, err
		}
		if err = w.Close(); err != nil {
			return cty.NilVal, err
		}
		wire := binary.LittleEndian.AppendUint32(b.Bytes(), crc32.ChecksumIEEE(raw))
		wire = binary.LittleEndian.AppendUint32(wire, uint32(len(raw)))
		return cty.StringVal(b64.EncodeToString(wire)), nil
	}, str)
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
	// Only the canonical hyphen positions are accepted. Compact
	// UUIDs are permitted without a URN prefix or enclosing braces.
	switch {
	case len(ns) == 45 && strings.EqualFold(ns[:9], "urn:uuid:"):
		ns = ns[9:]
	case len(ns) == 38 && ns[0] == '{' && ns[37] == '}':
		ns = ns[1:37]
	}
	if len(ns) == 36 && ns[8] == '-' && ns[13] == '-' && ns[18] == '-' && ns[23] == '-' {
		ns = strings.ReplaceAll(ns, "-", "")
	}
	if len(ns) != 32 {
		return cty.NilVal, invalid
	}
	b, e := hex.DecodeString(ns)
	if e != nil || len(b) != 16 {
		return cty.NilVal, invalid
	}
	sum := sha1.Sum(append(b, a[1].AsString()...))
	sum[6] = sum[6]&15 | 80
	sum[8] = sum[8]&63 | 128
	return cty.StringVal(fmt.Sprintf("%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])), nil
}
