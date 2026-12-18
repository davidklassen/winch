package project

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strconv"
	"unicode/utf8"

	"github.com/davidklassen/winch/internal/yamlx"
)

const includeNotHere = "!include works only in the value of a default, or of a variable in an inventory"

// include replaces each !include scalar in n, a variable value, with the
// content of the file that it names. A scalar whose file fails loses its tag,
// so the load reports no error that follows from it.
func (l *loader) include(n *yamlx.Node) []error {
	var errs []error
	walkTags(n, func(t *yamlx.Node) {
		if t.Tag != "!include" {
			return
		}
		v, err := l.included(t)
		if err != nil {
			errs = append(errs, err)
			t.Tag = ""
			return
		}
		*t = *v
	})
	return errs
}

// included returns the content of the file that the !include scalar t names:
// data for a JSON or YAML file, else a string.
func (l *loader) included(t *yamlx.Node) (*yamlx.Node, error) {
	name, _ := t.Value.(string)
	path := stepPath(t.Pos.File, name)
	f := l.stepFiles.byPath[path]
	if f == nil {
		data, executable, err := readRegular(projectPath(l.dir, path))
		if err != nil {
			return nil, yamlx.Errorf(t.Pos, "!include: %v", readError(path, err))
		}
		f = &stepFile{data: data, executable: executable}
		l.stepFiles.byPath[path] = f
	}
	f.included = true
	switch filepath.Ext(path) {
	case ".json":
		v, err := parseJSON(path, f.data)
		if err != nil {
			return nil, err
		}
		return yamlx.FromValue(v, t.Pos)
	case ".yaml", ".yml":
		n, err := yamlx.Parse(path, f.data)
		if err != nil {
			return nil, err
		}
		if tag := findTag(n); tag != nil {
			return nil, yamlx.Errorf(tag.Pos, "%s is not allowed in a file that !include reads", tag.Tag)
		}
		return n, nil
	}
	if !utf8.Valid(f.data) {
		return nil, yamlx.Errorf(t.Pos, "!include: %s is not UTF-8 text", path)
	}
	return &yamlx.Node{Kind: yamlx.Scalar, Value: string(f.data), Pos: t.Pos}, nil
}

// parseJSON returns the one JSON value in data, the content of file. A number
// without a fraction or an exponent is an int, as in YAML.
func parseJSON(file string, data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		if se, ok := errors.AsType[*json.SyntaxError](err); ok {
			return nil, yamlx.Errorf(offsetPos(file, data, int(se.Offset)-1), "%s", se)
		}
		return nil, yamlx.Errorf(offsetPos(file, data, len(data)), "the JSON ends before the value is complete")
	}
	rest := data[dec.InputOffset():]
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		at := len(data) - len(bytes.TrimLeft(rest, " \t\r\n"))
		return nil, yamlx.Errorf(offsetPos(file, data, at), "a JSON file holds one value")
	}
	return jsonNumbers(v), nil
}

func jsonNumbers(v any) any {
	switch v := v.(type) {
	case json.Number:
		if i, err := strconv.Atoi(v.String()); err == nil {
			return i
		}
		f, _ := v.Float64()
		return f
	case map[string]any:
		for k, x := range v {
			v[k] = jsonNumbers(x)
		}
	case []any:
		for i, x := range v {
			v[i] = jsonNumbers(x)
		}
	}
	return v
}

func offsetPos(file string, data []byte, at int) yamlx.Pos {
	before := data[:max(at, 0)]
	start := bytes.LastIndexByte(before, '\n') + 1
	return yamlx.Pos{File: file, Line: bytes.Count(before, []byte("\n")) + 1, Col: utf8.RuneCount(before[start:]) + 1}
}
