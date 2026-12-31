package lab

import (
	"fmt"
	"regexp"

	"gopkg.in/yaml.v3"
)

var plainNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)

// WHY: yaml.v3 cuts 1.5 down to 1 for an int and reads 010 as 8, so a test would use another number than its file shows https://github.com/go-yaml/yaml/blob/v3.0.1/decode.go
func checkNumbers(node *yaml.Node) error {
	if tag := node.ShortTag(); node.Kind == yaml.ScalarNode && (tag == "!!int" || tag == "!!float") && !plainNumber.MatchString(node.Value) {
		return fmt.Errorf("line %d: %s is not a plain whole number, such as 21; put it in quotes if it is text", node.Line, node.Value)
	}
	for _, child := range node.Content {
		if err := checkNumbers(child); err != nil {
			return err
		}
	}
	return nil
}
