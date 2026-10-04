package evaluate

import (
	"reflect"
	"testing"
)

// populate fills every exported field reachable from v with a non-zero
// value: every pointer allocated, every slice two elements long, every
// number non-zero. It is reflective on purpose, so a field added to
// Evaluation, Quote or a type they reach is populated -- and therefore
// checked by assertNoSharedMemory -- without anyone remembering to extend
// this test.
func populate(v reflect.Value, seed *float64) {
	*seed++
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		populate(v.Elem(), seed)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				populate(v.Field(i), seed)
			}
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		for i := 0; i < v.Len(); i++ {
			populate(v.Index(i), seed)
		}
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		k := reflect.New(v.Type().Key()).Elem()
		populate(k, seed)
		e := reflect.New(v.Type().Elem()).Elem()
		populate(e, seed)
		v.SetMapIndex(k, e)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(int64(*seed))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(uint64(*seed))
	case reflect.Float32, reflect.Float64:
		v.SetFloat(*seed + 0.5)
	case reflect.String:
		v.SetString("s")
	}
}

// assertNoSharedMemory walks a and b in parallel and fails on any
// non-empty pointer, slice or map they share: a deep copy must not leave a
// single word a caller of the copy could write through into the original.
func assertNoSharedMemory(t *testing.T, path string, a, b reflect.Value) {
	t.Helper()
	switch a.Kind() {
	case reflect.Pointer:
		if a.IsNil() || b.IsNil() {
			if a.IsNil() != b.IsNil() {
				t.Errorf("%s: nil-ness differs", path)
			}
			return
		}
		if a.Pointer() == b.Pointer() {
			t.Errorf("%s: pointer shared by original and copy", path)
		}
		assertNoSharedMemory(t, path, a.Elem(), b.Elem())
	case reflect.Struct:
		for i := 0; i < a.NumField(); i++ {
			assertNoSharedMemory(t, path+"."+a.Type().Field(i).Name, a.Field(i), b.Field(i))
		}
	case reflect.Slice:
		if a.Len() == 0 {
			return
		}
		if a.Pointer() == b.Pointer() {
			t.Errorf("%s: slice backing array shared by original and copy", path)
		}
		for i := 0; i < a.Len(); i++ {
			assertNoSharedMemory(t, path+"[]", a.Index(i), b.Index(i))
		}
	case reflect.Map:
		if a.Len() > 0 && a.Pointer() == b.Pointer() {
			t.Errorf("%s: map shared by original and copy", path)
		}
	}
}

func TestEvaluationCloneSharesNoMemory(t *testing.T) {
	var ev Evaluation
	seed := 0.0
	populate(reflect.ValueOf(&ev).Elem(), &seed)

	got := ev.Clone()
	if !reflect.DeepEqual(got, ev) {
		t.Fatalf("Clone changed a value:\n got %+v\nwant %+v", got, ev)
	}
	assertNoSharedMemory(t, "Evaluation", reflect.ValueOf(ev), reflect.ValueOf(got))
}

func TestPrefilterMeasurementCloneSharesNoMemory(t *testing.T) {
	var m PrefilterMeasurement
	seed := 0.0
	populate(reflect.ValueOf(&m).Elem(), &seed)

	got := m.Clone()
	if !reflect.DeepEqual(got, m) {
		t.Fatalf("Clone changed a value:\n got %+v\nwant %+v", got, m)
	}
	assertNoSharedMemory(t, "PrefilterMeasurement", reflect.ValueOf(m), reflect.ValueOf(got))
}

// TestCloneKeepsNilAndEmptyDistinct pins that a copy does not turn an
// absent pointer or nil slice into a present zero value: several of these
// fields mean "unknown" when nil (BuyWaitH, FillH, HoldH, an empty Fill
// ladder), and a copy that invented a value would change a Quote's
// arithmetic.
func TestCloneKeepsNilAndEmptyDistinct(t *testing.T) {
	ev := Evaluation{Best: &Quote{}}
	got := ev.Clone()
	if !reflect.DeepEqual(got, ev) {
		t.Fatalf("Clone of sparse Evaluation:\n got %+v\nwant %+v", got, ev)
	}
	if got.Best == ev.Best {
		t.Error("Best pointer shared by original and copy")
	}
	if (Evaluation{}).Clone().Best != nil {
		t.Error("Clone invented a Best quote")
	}
}
