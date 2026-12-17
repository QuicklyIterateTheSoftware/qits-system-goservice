package targets

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"qits.wohlben.eu/qits-system-goservice/internal/syserr"
)

func TestNonUUIDLookupsReturnNotFoundOrBadRequest(t *testing.T) {
	ctx := context.Background()
	svc := &Service{}

	if _, err := svc.GetLease(ctx, "img-6987ca891fb1563e"); err == nil {
		t.Fatal("expected error for non-UUID lease id")
	} else {
		var se *syserr.Error
		if !errors.As(err, &se) || se.Status != http.StatusNotFound {
			t.Fatalf("GetLease(non-UUID) = %v, want 404 NotFound", err)
		}
	}

	if _, err := svc.getTarget(ctx, "not-a-uuid"); err == nil {
		t.Fatal("expected error for non-UUID target id")
	} else {
		var se *syserr.Error
		if !errors.As(err, &se) || se.Status != http.StatusNotFound {
			t.Fatalf("getTarget(non-UUID) = %v, want 404 NotFound", err)
		}
	}

	if _, err := svc.GetLeaseExecView(ctx, "01a28489-bcd2-75ac-bbe3-6f20d705958d", "not-a-uuid"); err == nil {
		t.Fatal("expected error for non-UUID exec id")
	} else {
		var se *syserr.Error
		if !errors.As(err, &se) || se.Status != http.StatusNotFound {
			t.Fatalf("GetLeaseExecView(non-UUID) = %v, want 404 NotFound", err)
		}
	}

	badTarget := "not-a-uuid"
	if _, err := svc.ListLeases(ctx, LeaseFilter{TargetID: &badTarget}); err == nil {
		t.Fatal("expected error for non-UUID targetId filter")
	} else {
		var se *syserr.Error
		if !errors.As(err, &se) || se.Status != http.StatusBadRequest {
			t.Fatalf("ListLeases(non-UUID targetId) = %v, want 400 BadRequest", err)
		}
	}
}
