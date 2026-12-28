// Package symbols holds the generated Yaegi symbol table for loomos packages.
package symbols

import "reflect"

// Symbols is populated by the generated files in this package and passed to
// interp.Interpreter.Use.
var Symbols = map[string]map[string]reflect.Value{}
