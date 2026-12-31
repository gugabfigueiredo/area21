package lab

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// ErrInvalidChange reports a change that does not fit the test cases it is meant for.
var ErrInvalidChange = errors.New("invalid change")

// Change is one change to test cases, made with Use or Set.
type Change struct {
	arg   string
	slot  Role
	path  []string
	value *yaml.Node
}

func (c Change) String() string { return c.arg }

// ChangedTests is a test file after changes, with the cases it holds.
type ChangedTests struct {
	YAML  []byte
	Cases []TestCase
}

// Use reads <slot>=<part>, which puts a part in a slot of the lab. A part in braces is a description, in YAML or JSON.
func Use(raw string) (Change, error) {
	change := Change{arg: "--use " + raw}
	slot, part, found := strings.Cut(raw, "=")
	slot, part = strings.TrimSpace(slot), strings.TrimSpace(part)
	if !found || slot == "" || part == "" {
		return Change{}, change.refuse(errors.New("it has the form <slot>=<part>, such as relay=khatru"))
	}
	if Role(slot) == RoleApp {
		return Change{}, change.refuse(errors.New("no other app can fill this slot yet"))
	}
	filling := slotPart{name: part}
	value := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: canonical(part)}
	if strings.HasPrefix(part, "{") {
		var err error
		if value, err = readValue(part); err != nil {
			return Change{}, change.refuse(err)
		}
		filling = slotPart{described: value}
	}
	if _, err := filling.fill(Role(slot)); err != nil {
		return Change{}, change.refuse(err)
	}
	change.slot, change.value = Role(slot), value
	return change, nil
}

// Set reads <path>=<value>. The path counts from 1, the value is YAML or JSON, and null removes what the path names.
func Set(raw string) (Change, error) {
	change := Change{arg: "--set " + raw}
	path, value, found := strings.Cut(raw, "=")
	change.path = strings.Split(strings.TrimSpace(path), ".")
	if !found || slices.Contains(change.path, "") {
		return Change{}, change.refuse(errors.New("it has the form <path>=<value>, such as app.1.pay=100"))
	}
	if slices.Contains(change.path, "<<") {
		return Change{}, change.refuse(errors.New("<< merges values while a file is read; set each value by its own path"))
	}
	switch change.path[0] {
	case "parts":
		return Change{}, change.refuse(errors.New("use --use <slot>=<part> for the parts a lab starts with"))
	case "cases":
		return Change{}, change.refuse(errors.New("a path starts inside a case, such as app.1.pay; choose the case with --case"))
	}
	var err error
	if change.value, err = readValue(value); err != nil {
		return Change{}, change.refuse(err)
	}
	return change, nil
}

func readValue(raw string) (*yaml.Node, error) {
	missing := errors.New("the value is missing; null removes what is there")
	dec := yaml.NewDecoder(strings.NewReader(raw))
	var doc yaml.Node
	if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
		return nil, missing
	} else if err != nil {
		return nil, err
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New("the value is more than one YAML document")
	}
	if err := doc.Decode(new(any)); err != nil {
		return nil, err
	}
	if err := checkNumbers(&doc); err != nil {
		return nil, err
	}
	value := expand(doc.Content[0])
	if value.Kind == yaml.ScalarNode && value.Style == 0 && value.Value == "" {
		return nil, missing
	}
	return value, nil
}

func (c Change) refuse(err error) error {
	return fmt.Errorf("%w: %s: %w", ErrInvalidChange, c.arg, err)
}

// ChangeTestCases takes the cases with these names out of a test file and applies the changes in their order.
// The cases are read back from the YAML it returns, so that file holds exactly what they do.
func ChangeTestCases(raw []byte, names []string, changes []Change) (ChangedTests, error) {
	if _, err := ParseTestCases(raw); err != nil {
		return ChangedTests{}, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return ChangedTests{}, err
	}
	doc.Content[0] = expand(doc.Content[0])
	file := doc.Content[0]
	cases := field(file, "cases")
	cases.Content = slices.DeleteFunc(cases.Content, func(one *yaml.Node) bool { return !slices.Contains(names, caseName(one)) })
	if len(cases.Content) != len(names) {
		return ChangedTests{}, fmt.Errorf("%w: %d cases were chosen and %d found: %s", ErrInvalidChange, len(names), len(cases.Content), strings.Join(names, "; "))
	}
	changed := make([][]string, len(cases.Content))
	for _, change := range changes {
		if err := change.apply(file, cases.Content, changed); err != nil {
			return ChangedTests{}, change.refuse(err)
		}
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := errors.Join(enc.Encode(&doc), enc.Close()); err != nil {
		return ChangedTests{}, err
	}
	parsed, err := ParseTestCases(out.Bytes())
	if err != nil {
		var args []string
		for _, change := range changes {
			args = append(args, change.arg)
		}
		return ChangedTests{}, fmt.Errorf("%w: with %s: %w", ErrInvalidChange, strings.Join(args, " "), err)
	}
	for i := range parsed {
		parsed[i].Changed = changed[i]
	}
	return ChangedTests{YAML: out.Bytes(), Cases: parsed}, nil
}

func (c Change) apply(file *yaml.Node, cases []*yaml.Node, changed [][]string) error {
	if c.slot != "" {
		return c.use(file, cases, changed)
	}
	if c.path[0] == "for" {
		return c.forAll(file, c.path, changed)
	}
	for i, one := range cases {
		name := caseName(one)
		note, err := assign(one, c.path, 0, c.value)
		if err != nil {
			return fmt.Errorf("case %q: %w", name, err)
		}
		changed[i] = append(changed[i], note)
	}
	return nil
}

func (c Change) forAll(at *yaml.Node, path []string, changed [][]string) error {
	note, err := assign(at, path, 0, c.value)
	if err != nil {
		return err
	}
	for i := range changed {
		changed[i] = append(changed[i], note)
	}
	return nil
}

func (c Change) use(file *yaml.Node, cases []*yaml.Node, changed [][]string) error {
	parts := field(file, "parts")
	if filling := field(parts, string(c.slot)); filling != nil {
		filling.Value = canonical(filling.Value)
		return c.forAll(parts, []string{string(c.slot)}, changed)
	}
	for i, one := range cases {
		var filling *yaml.Node
		if c.slot != RoleRelay {
			filling = filler(field(one, "add"), c.slot)
		}
		if filling == nil {
			return fmt.Errorf("case %q has no part in the %s slot to replace", caseName(one), c.slot)
		}
		part := field(filling, "part")
		part.Value = canonical(part.Value)
		changed[i] = append(changed[i], note(string(c.slot), describe(part), describe(c.value)))
		*part = *c.value
	}
	return nil
}

// canonical gives a part of a21 the one name it goes by, and leaves the address of any other as it is.
func canonical(raw string) string {
	if part, err := findPart(raw); err == nil && part.Outside == nil {
		return part.Name
	}
	return strings.TrimSpace(raw)
}

func filler(add *yaml.Node, slot Role) *yaml.Node {
	if add == nil {
		return nil
	}
	for _, one := range add.Content {
		if part, err := findPart(text(field(one, "part"))); err == nil && part.Role == slot {
			return one
		}
	}
	return nil
}

// assign puts value where path leads from node and says what it changed. The segments before at are already walked.
func assign(node *yaml.Node, path []string, at int, value *yaml.Node) (string, error) {
	here, whole := strings.Join(path[:at], "."), strings.Join(path, ".")
	if here == "" {
		here = "it"
	}
	var i, width int
	switch node.Kind {
	case yaml.MappingNode:
		i, width = keyIndex(node, path[at])+1, 2
	case yaml.SequenceNode:
		i, width = elementIndex(node, path[at]), 1
	default:
		return "", fmt.Errorf("%s is a single value, so there is no %s in it", here, path[at])
	}
	last, removes := at == len(path)-1, value.ShortTag() == "!!null"
	found := i >= width-1 && i < len(node.Content)
	switch {
	case found && !last:
		return assign(node.Content[i], path, at+1, value)
	case found && removes:
		before := describe(node.Content[i])
		node.Content = slices.Delete(node.Content, i-width+1, i+1)
		return note(whole, before, "removed"), nil
	case found:
		before := describe(node.Content[i])
		node.Content[i] = expand(value)
		return note(whole, before, describe(value)), nil
	case !last || removes:
		return "", fmt.Errorf("%s has no %s (%s)", here, path[at], contents(node))
	case node.Kind == yaml.MappingNode:
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: path[at]}, expand(value))
	case path[at] == strconv.Itoa(len(node.Content)+1):
		node.Content = append(node.Content, expand(value))
	default:
		return "", fmt.Errorf("%s has no %s (%s)", here, path[at], contents(node))
	}
	return note(whole, "not set", describe(value)), nil
}

func note(what, before, after string) string {
	if before == after {
		return fmt.Sprintf("%s: %s as before", what, after)
	}
	return fmt.Sprintf("%s: %s -> %s", what, before, after)
}

func contents(node *yaml.Node) string {
	if node.Kind == yaml.SequenceNode {
		return fmt.Sprintf("it has %d, counted from 1", len(node.Content))
	}
	var keys []string
	for i := 0; i < len(node.Content); i += 2 {
		keys = append(keys, node.Content[i].Value)
	}
	return "it has: " + strings.Join(keys, ", ")
}

// elementIndex finds an element by its number, or a part by its name. It returns -1 when there is none.
func elementIndex(list *yaml.Node, segment string) int {
	if n, err := strconv.Atoi(segment); err == nil {
		if n < 1 || n > len(list.Content) {
			return -1
		}
		return n - 1
	}
	return slices.IndexFunc(list.Content, func(one *yaml.Node) bool {
		if name := text(field(one, "name")); name != "" {
			return name == segment
		}
		part, err := findPart(text(field(one, "part")))
		return err == nil && part.Name == segment
	})
}

func keyIndex(mapping *yaml.Node, key string) int {
	for i := 0; i < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return i
		}
	}
	return -2
}

func field(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	if i := keyIndex(node, key); i >= 0 {
		return node.Content[i+1]
	}
	return nil
}

func text(node *yaml.Node) string {
	if node == nil {
		return ""
	}
	return node.Value
}

// caseName reads the name as ParseTestCases does.
func caseName(one *yaml.Node) string {
	var name string
	if node := field(one, "name"); node == nil || node.Decode(&name) != nil {
		return ""
	}
	return strings.TrimSpace(name)
}

// expand copies a node with every alias and merge written out, so that a change to one place stays there.
func expand(node *yaml.Node) *yaml.Node {
	if node.Kind == yaml.AliasNode {
		return expand(node.Alias)
	}
	out := *node
	out.Anchor, out.Content = "", nil
	var merged []*yaml.Node
	for i, child := range node.Content {
		switch {
		case node.Kind != yaml.MappingNode || i%2 == 1:
			continue
		case child.ShortTag() == "!!merge":
			from := expand(node.Content[i+1])
			if from.Kind == yaml.MappingNode {
				from = &yaml.Node{Content: []*yaml.Node{from}}
			}
			merged = append(merged, from.Content...)
		default:
			out.Content = append(out.Content, expand(child), expand(node.Content[i+1]))
		}
	}
	if node.Kind != yaml.MappingNode {
		for _, child := range node.Content {
			out.Content = append(out.Content, expand(child))
		}
	}
	for _, from := range merged {
		for i := 0; i < len(from.Content); i += 2 {
			if keyIndex(&out, from.Content[i].Value) < 0 {
				out.Content = append(out.Content, from.Content[i], from.Content[i+1])
			}
		}
	}
	return &out
}

func describe(node *yaml.Node) string {
	raw, err := yaml.Marshal(flat(node))
	if err != nil {
		return node.Value
	}
	return strings.ReplaceAll(strings.TrimSpace(string(raw)), "\n", " ")
}

func flat(node *yaml.Node) *yaml.Node {
	out := yaml.Node{Kind: node.Kind, Tag: node.Tag, Value: node.Value, Style: yaml.FlowStyle}
	if node.Kind == yaml.ScalarNode {
		out.Style = node.Style & (yaml.DoubleQuotedStyle | yaml.SingleQuotedStyle)
	}
	for _, child := range node.Content {
		out.Content = append(out.Content, flat(child))
	}
	return &out
}
