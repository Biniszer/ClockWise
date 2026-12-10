package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestAThirdConcurrentExportIsRefused(t *testing.T) {
	t.Parallel()
	s := New(nil, time.Now, nil)
	for range MaxExports {
		s.exporting <- struct{}{}
	}
	if _, err := s.RunExport(context.Background(), uuid.New(), ExportInput{}); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	<-s.exporting
	if len(s.exporting) != MaxExports-1 {
		t.Fatal("refused export took a slot")
	}
}
