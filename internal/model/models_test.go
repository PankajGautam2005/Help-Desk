package model

import (
	"reflect"
	"testing"
)

func TestStringSliceValueAndScan(t *testing.T) {
	original := StringSlice{"search_resolved_tickets", "search_kb", "draft_reply"}

	val, err := original.Value()
	if err != nil {
		t.Fatalf("Value() failed: %v", err)
	}

	var decoded StringSlice
	if err := decoded.Scan([]byte(val.(string))); err != nil {
		t.Fatalf("Scan() failed: %v", err)
	}

	if !reflect.DeepEqual(original, decoded) {
		t.Fatalf("expected %v, got %v", original, decoded)
	}

	var nilDecoded StringSlice
	if err := nilDecoded.Scan(nil); err != nil {
		t.Fatalf("Scan(nil) failed: %v", err)
	}
	if len(nilDecoded) != 0 {
		t.Fatalf("expected empty slice for nil, got %v", nilDecoded)
	}
}

func TestEnumValidators(t *testing.T) {
	if !RoleCustomer.IsValid() || !RoleStaff.IsValid() || !RoleAdmin.IsValid() {
		t.Fatal("expected valid user roles")
	}
	if UserRole("superuser").IsValid() {
		t.Fatal("expected invalid user role")
	}

	if !TicketStatusOpen.IsValid() || !TicketStatusInProgress.IsValid() || !TicketStatusResolved.IsValid() || !TicketStatusClosed.IsValid() {
		t.Fatal("expected valid ticket statuses")
	}
	if TicketStatus("archived").IsValid() {
		t.Fatal("expected invalid ticket status")
	}

	if !PriorityLow.IsValid() || !PriorityMedium.IsValid() || !PriorityHigh.IsValid() {
		t.Fatal("expected valid priorities")
	}
	if !CategoryAccount.IsValid() || !CategoryBilling.IsValid() || !CategoryTechnical.IsValid() || !CategoryOther.IsValid() {
		t.Fatal("expected valid categories")
	}
	if !TriagePending.IsValid() || !TriageProcessing.IsValid() || !TriageDone.IsValid() || !TriageFailed.IsValid() {
		t.Fatal("expected valid triage statuses")
	}
	if !DraftPendingReview.IsValid() || !DraftApproved.IsValid() || !DraftRejected.IsValid() {
		t.Fatal("expected valid draft statuses")
	}
}
