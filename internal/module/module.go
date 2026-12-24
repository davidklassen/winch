// Package module defines what each module provides to the rest of winch.
// Each module is its own package and returns a Module.
package module

import (
	"github.com/davidklassen/winch/internal/value"
)

// Names are the modules of winch, in the order of the reference.
var Names = []string{"pkg", "repo", "upgrade", "debconf", "file", "dir", "link", "line",
	"download", "service", "user", "group", "hostname", "timezone", "firewall", "certbot",
	"reboot", "cmd"}

type Type int

const (
	Text     Type = iota
	Bool          // true or false
	Int           // a whole number
	Duration      // such as 90s or 1h30m
	Texts         // text or a list of text values
	File          // the path of a file of the project
	Template      // the path of a template file
	Any           // any value, which the module checks
)

var typeNames = []string{"text", "true or false", "a whole number", "a duration, such as 90s",
	"text or a list of text values", "the path of a file", "the path of a template file", "any value"}

func (t Type) String() string {
	return typeNames[t]
}

// Field is a key of a step of the module.
type Field struct {
	Name     string
	Type     Type
	Required bool
	Doc      string
}

type Module struct {
	Name   string
	Doc    string // the reference, without the fields
	Fields []Field
	// Check returns the load errors of a step beyond the types of its
	// fields. v is the map of the module in the step.
	Check func(v *value.Value) []error
}

// Field returns the field with the name, or nil.
func (m *Module) Field(name string) *Field {
	for i := range m.Fields {
		if m.Fields[i].Name == name {
			return &m.Fields[i]
		}
	}
	return nil
}
