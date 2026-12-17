package main

// Create and edit as a form, built from the resource type's own schema, so every
// type gets one. A field is typed into a box, picked from a list, or for nested
// values edited as JSON.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	cfntypes "github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	tea "github.com/charmbracelet/bubbletea"
)

type field struct {
	name, kind, about string
	options           []string
	required          bool
}

// schemaFields are the settable properties, required ones first.
func schemaFields(schema string, editing bool) ([]field, error) {
	var s struct {
		Properties map[string]struct {
			Type        any    `json:"type"`
			Description string `json:"description"`
			Enum        []any  `json:"enum"`
		} `json:"properties"`
		Required   []string `json:"required"`
		ReadOnly   []string `json:"readOnlyProperties"`
		CreateOnly []string `json:"createOnlyProperties"`
	}
	if err := json.Unmarshal([]byte(schema), &s); err != nil {
		return nil, err
	}
	fixed := s.ReadOnly
	if editing {
		fixed = append(fixed, s.CreateOnly...)
	}
	var out []field
	for name, p := range s.Properties {
		if slices.Contains(fixed, "/properties/"+name) {
			continue
		}
		kind, _ := p.Type.(string)
		f := field{name: name, kind: cmp.Or(kind, "object"), about: oneLine(p.Description), required: slices.Contains(s.Required, name)}
		for _, e := range p.Enum {
			f.options = append(f.options, cell(e))
		}
		if f.kind == "boolean" {
			f.options = []string{"true", "false"}
		}
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b field) int {
		if a.required != b.required {
			if a.required {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.name, b.name)
	})
	return out, nil
}

// parse turns typed text into the value the field's kind wants.
func (f field) parse(text string) (any, error) {
	switch f.kind {
	case "string":
		return text, nil
	case "boolean":
		return strconv.ParseBool(text)
	case "integer", "number":
		if !json.Valid([]byte(text)) {
			return nil, errors.New(f.name + " must be a number")
		}
		if _, err := strconv.ParseFloat(text, 64); err != nil {
			return nil, errors.New(f.name + " must be a number")
		}
		return json.Number(text), nil
	}
	var v any
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		return nil, errors.New(f.name + " must be JSON")
	}
	return v, nil
}

func (f field) show(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return oneLine(x)
	}
	return toJSON(v)
}

// hidden is show for the field list, where secrets stay off screen until opened.
func (f field) hidden(v any) string {
	name := strings.ToLower(f.name)
	if v != nil && (strings.Contains(name, "environment") || strings.Contains(name, "password") || strings.Contains(name, "secretstring")) {
		return "•••••••• (enter to see)"
	}
	return f.show(v)
}

type formState struct {
	fields   []field
	original string // current JSON when editing
	values   map[string]any
}

func (s *formState) table(submit, raw keyFunc, verb string) table {
	t := table{cols: []string{"Field", "Value", "Type"}}
	t.rows = append(t.rows,
		row{id: "submit", cells: []string{"✔ " + verb, "review the change, then confirm", ""}, open: submit},
		row{id: "raw", cells: []string{"{ } Edit everything as JSON", "", ""}, open: raw})
	for _, f := range s.fields {
		name := f.name
		if f.required {
			name += " *"
		}
		set := func(m *model, text string) tea.Cmd {
			if text == "" {
				delete(s.values, f.name)
			} else if v, err := f.parse(text); err != nil {
				m.status = "could not set: " + err.Error()
			} else {
				s.values[f.name] = v
			}
			m.top().table = s.table(submit, raw, verb)
			return nil
		}
		open := func(m *model) tea.Cmd {
			current := f.show(s.values[f.name])
			switch {
			case len(f.options) > 0:
				return m.choose(f.name, f.options, current, set)
			case f.kind == "object" || f.kind == "array":
				text := map[string]string{"object": "{\n  \n}", "array": "[\n  \n]"}[f.kind]
				if v, ok := s.values[f.name]; ok {
					text, _ = pretty(v)
				}
				return m.editText(text, set)
			}
			return m.ask(f.name+"  "+f.about, current, set)
		}
		t.rows = append(t.rows, row{id: f.name, cells: []string{name, f.hidden(s.values[f.name]), f.kind}, open: open, edit: open,
			remove: func(m *model) tea.Cmd { return set(m, "") }})
	}
	return t
}

// choose is a pick-one popup.
func (m *model) choose(title string, options []string, current string, then func(*model, string) tea.Cmd) tea.Cmd {
	s := &screen{title: title, kind: "choice", table: table{cols: []string{"Value"}}}
	for i, o := range options {
		if o == current {
			s.cursor = i
		}
		s.table.rows = append(s.table.rows, row{id: o, cells: []string{o}, open: func(m *model) tea.Cmd { return then(m, o) }})
	}
	return m.push(s)
}

// resourceForm edits resource id of typ, or creates one when id is empty.
func (m *model) resourceForm(typ, id string) tea.Cmd {
	state := &formState{values: map[string]any{}}
	verb, title := "Create", "Create "+kindName(typ)
	act := createAction(typ)
	if id != "" {
		verb, title, act = "Save changes", "Edit "+shortName(id), editAction(typ, id)
	}
	act.form = nil // what the form runs is the plain action
	item := row{id: id, typ: typ}
	submit := func(m *model) tea.Cmd {
		values := state.values
		if id == "" {
			for _, f := range state.fields {
				if _, ok := values[f.name]; f.required && !ok {
					m.status = "could not create: " + f.name + " is required"
					return nil
				}
			}
		}
		input, err := pretty(values)
		if err != nil {
			m.status = err.Error()
			return nil
		}
		return m.confirm(pending{a: act, item: item, original: state.original, input: input})
	}
	raw := func(m *model) tea.Cmd {
		if id != "" {
			return m.start(act, item) // the current resource in the editor
		}
		text, _ := pretty(state.values)
		a := act
		a.template, a.input = nil, text
		return m.start(a, item)
	}
	m.push(&screen{title: title, kind: "panel", item: &item, keep: true})
	s := m.top()
	s.load = func(ctx context.Context, cfg aws.Config, _ time.Duration) (result, error) {
		out, err := cloudformation.NewFromConfig(cfg).DescribeType(ctx, &cloudformation.DescribeTypeInput{Type: cfntypes.RegistryTypeResource, TypeName: &typ})
		if err != nil {
			return result{}, err
		}
		if state.fields, err = schemaFields(aws.ToString(out.Schema), id != ""); err != nil {
			return result{}, err
		}
		if id != "" {
			if state.original, err = getResource(ctx, cfg, typ, id); err != nil {
				return result{}, err
			}
			// Everything current is kept, so only what you change is patched.
			current, err := decode(state.original)
			if err != nil {
				return result{}, err
			}
			state.values = maps.Clone(current)
		}
		return result{table: state.table(submit, raw, verb)}, nil
	}
	return m.fetch(s)
}
