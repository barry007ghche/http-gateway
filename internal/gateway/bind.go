package gateway

import (
	"bytes"
	"encoding/json"
	"github.com/cloudwego/hertz/pkg/app"
	"io"
	"mime"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

var keyPattern = regexp.MustCompile("^[a-zA-Z0-9._:-]{1,128}$")
var phonePattern = regexp.MustCompile("^[+]?[0-9]{7,15}$")
var codePattern = regexp.MustCompile("^[0-9]{4,8}$")

type input struct {
	room, song uint64
	q          string
	values     map[string]string
}

func number(s string) uint64 {
	n, e := strconv.ParseUint(s, 10, 64)
	if e != nil || strconv.FormatUint(n, 10) != s {
		return 0
	}
	return n
}

// Current request schemas are flat string objects. Token parsing rejects
// duplicate keys (including escaped spellings), nulls and trailing values.
func decode(raw []byte, fields string) (map[string]string, *failure) {
	if !utf8.Valid(raw) {
		return nil, invalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, e := d.Token(); e != nil || t != json.Delim('{') {
		return nil, invalid
	}
	out := map[string]string{}
	for d.More() {
		k, e := d.Token()
		name, ok := k.(string)
		if e != nil || !ok || name == "" || strings.Contains(name, " ") || !strings.Contains(" "+fields+" ", " "+name+" ") {
			return nil, invalid
		}
		if _, dup := out[name]; dup {
			return nil, invalid
		}
		v, e := d.Token()
		s, ok := v.(string)
		if e != nil || !ok || len(s) > 4096 {
			return nil, invalid
		}
		out[name] = s
	}
	if t, e := d.Token(); e != nil || t != json.Delim('}') {
		return nil, invalid
	}
	if _, e := d.Token(); e != io.EOF {
		return nil, invalid
	}
	return out, nil
}
func bind(c *app.RequestContext, r route) (input, *failure) {
	var a input
	q, err := url.ParseQuery(string(c.URI().QueryString()))
	if err != nil {
		return a, invalid
	}
	if r.id == "searchSongs" {
		a.q = strings.TrimSpace(q.Get("q"))
		if len(q) != 1 || len(q["q"]) != 1 || a.q == "" || len(a.q) > 200 {
			return a, invalid
		}
	} else if len(q) != 0 {
		return a, invalid
	}
	if strings.Contains(r.path, ":roomId") {
		a.room = number(c.Param("roomId"))
		if a.room == 0 {
			return a, invalid
		}
	}
	raw := c.Request.Body()
	if r.fields == "" {
		if len(raw) != 0 {
			return a, invalid
		}
		return a, nil
	}
	if t, _, e := mime.ParseMediaType(string(c.GetHeader("Content-Type"))); e != nil || t != "application/json" {
		return a, fail(415, "UNSUPPORTED_MEDIA_TYPE")
	}
	v, f := decode(raw, r.fields)
	if f != nil {
		return a, f
	}
	a.values = v
	switch r.id {
	case "requestCode":
		if !phonePattern.MatchString(v["phone"]) || (v["purpose"] != "login" && v["purpose"] != "register") {
			return a, invalid
		}
	case "login", "register":
		if !keyPattern.MatchString(v["challengeId"]) || !codePattern.MatchString(v["code"]) {
			return a, invalid
		}
	case "refreshSession":
		if strings.TrimSpace(v["refreshToken"]) == "" {
			return a, invalid
		}
	case "enqueueSong":
		a.song = number(v["songId"])
		if a.song == 0 {
			return a, invalid
		}
	}
	return a, nil
}
