package catalog

import (
	"errors"
	"testing"

	dbgen "github.com/islishude/etherview/internal/db/gen"
)

func TestTraceFrameNullableFieldsAndLimits(t *testing.T) {
	reader := &Postgres{options: Options{MaxTraceDataBytes: 2, MaxTextBytes: 2}}
	empty := ""
	row := dbgen.CatalogTransactionTraceRow{CallType: "CALL", Input: []byte{}, Error: &empty}
	frame, err := reader.projectTraceFrame(row)
	if err != nil || frame.frame.Input == nil || *frame.frame.Input != "0x" || frame.frame.Output != nil ||
		frame.frame.Error == nil || *frame.frame.Error != "" || frame.frame.Execution != nil || frame.frame.Gas != nil {
		t.Fatalf("nullable root = %+v, %v", frame, err)
	}
	row.TracePath, row.ParentPath, row.Depth = "0", &empty, 1
	row.Input, row.Output = []byte{1}, []byte{2}
	frame, err = reader.projectTraceFrame(row)
	if err != nil || frame.dataBytes != 2 || frame.frame.ParentPath == nil || len(frame.frame.ParentPath) != 0 {
		t.Fatalf("child at budget = %+v, %v", frame, err)
	}
	for _, tc := range []struct {
		name   string
		change func(*dbgen.CatalogTransactionTraceRow)
		want   error
	}{
		{"over byte budget", func(r *dbgen.CatalogTransactionTraceRow) { r.Output = []byte{2, 3} }, ErrLimitExceeded},
		{"execution identity before byte budget", func(r *dbgen.CatalogTransactionTraceRow) {
			r.ToAddress = make([]byte, 20)
			r.ExecutionResolution = "direct"
			r.Output = []byte{2, 3}
		}, ErrCorruptData},
		{"direct revert requires revert", func(r *dbgen.CatalogTransactionTraceRow) { r.DirectReverted = true }, ErrCorruptData},
		{"parent budget before revert", func(r *dbgen.CatalogTransactionTraceRow) {
			parent := "123"
			r.ParentPath = &parent
			r.DirectReverted = true
		}, ErrLimitExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := row
			tc.change(&input)
			if _, err := reader.projectTraceFrame(input); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}
