//go:build !unix

package lab

import "context"

func lockImports(context.Context, string) (func(), error) {
	return func() {}, nil
}
