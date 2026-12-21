package store_test

import (
	"context"
	"reflect"
	"testing"
)

// Every query reports a database failure to its caller instead of swallowing it: with the
// context already cancelled no statement can run, so each method must return a non-nil error.
func TestQueriesSurfaceDatabaseErrors(t *testing.T) {
	q, _ := openQ(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	v := reflect.ValueOf(q)
	ty := v.Type()
	checked := 0
	for i := 0; i < ty.NumMethod(); i++ {
		m := ty.Method(i)
		if m.Name == "WithTx" {
			continue
		}
		args := []reflect.Value{reflect.ValueOf(ctx)}
		for j := 2; j < m.Type.NumIn(); j++ { // 0 is the receiver, 1 the context
			args = append(args, reflect.Zero(m.Type.In(j)))
		}
		out := v.Method(i).Call(args)
		errV := out[len(out)-1]
		if errV.IsNil() {
			t.Errorf("%s: no error with a cancelled context", m.Name)
		}
		checked++
	}
	if checked < 80 {
		t.Fatalf("only %d query methods checked; the generated set shrank or reflection missed some", checked)
	}
}
