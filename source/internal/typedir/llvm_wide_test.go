package typedir

import (
	"strings"
	"testing"
)

// Container counts in LLVM IR must be pointer-sized on a 64-bit target: the
// runtime structs already store i64 len/cap, and the helper signatures used to
// truncate them to i32 on the way out.
func TestLLVMContainerCountsArePointerSized(t *testing.T) {
	src := `program llvm_wide
@ main || do
	a: array[int] = [1, 2, 3]
	v: view[int] = a.view(0, 2)
	print(len(a))
	print(v.length)
	a[1] = 9
$
`
	program, err := lowerForTest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	ir, err := EmitLLVMIR(program)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"define i64 @ahoy_arr_int_len(ptr %a)",
		"define i64 @ahoy_view_int_len(ptr %v)",
		"define ptr @ahoy_view_int_new(ptr %base, i64 %start, i64 %end)",
		"define void @ahoy_arr_int_set(ptr %a, i64 %i, i32 %v)",
		"call i64 @ahoy_arr_int_len(ptr",
		"call i64 @ahoy_view_int_len(ptr",
		"call void @ahoy_arr_int_set(ptr",
	} {
		if !strings.Contains(ir, want) {
			t.Errorf("LLVM IR missing %q", want)
		}
	}
	if strings.Contains(ir, "define i32 @ahoy_arr_int_len") ||
		strings.Contains(ir, "define i32 @ahoy_view_int_len") ||
		strings.Contains(ir, "@ahoy_arr_int_set(ptr %s, i32") {
		t.Error("LLVM runtime still has 32-bit length/index helpers")
	}
}
