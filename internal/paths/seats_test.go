package paths

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// <marvel home>/seats/ is the one place a scoped seat may write in marvel's
// home, so marvel keeps nothing of its own there.
func TestSeatsFolderIsNotMarvels(t *testing.T) {
	t.Parallel()
	l := WithHome("/m")
	seats := filepath.Join(l.Home, "seats")
	v := reflect.ValueOf(l)
	seen := 0
	for i := range v.NumMethod() {
		fn := v.Method(i)
		var args []reflect.Value
		for k := range fn.Type().NumIn() {
			if fn.Type().In(k).Kind() != reflect.String {
				break
			}
			args = append(args, reflect.ValueOf("x").Convert(fn.Type().In(k)))
		}
		if len(args) != fn.Type().NumIn() {
			continue
		}
		for _, out := range fn.Call(args) {
			p, ok := out.Interface().(string)
			if !ok {
				continue
			}
			seen++
			if p == seats || strings.HasPrefix(p, seats+string(filepath.Separator)) {
				t.Errorf("Layout.%s returns %s", v.Type().Method(i).Name, p)
			}
		}
	}
	if seen < 10 {
		t.Fatalf("only %d paths looked at", seen)
	}
}
