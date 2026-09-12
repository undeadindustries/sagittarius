package promptimg

import "testing"

func TestValidate(t *testing.T) {
	t.Parallel()
	if err := Validate("image/png", 16); err != nil {
		t.Fatalf("png: %v", err)
	}
	if err := Validate("image/jpg", 16); err != nil {
		t.Fatalf("jpg alias: %v", err)
	}
	if err := Validate("application/pdf", 16); err == nil {
		t.Fatal("expected reject pdf")
	}
	if err := Validate("image/png", MaxBytes+1); err == nil {
		t.Fatal("expected reject oversized")
	}
	if err := Validate("image/png", 0); err == nil {
		t.Fatal("expected reject empty")
	}
}

func TestValidateCap(t *testing.T) {
	t.Parallel()
	if err := ValidateCap("image/png", 8, 16); err != nil {
		t.Fatalf("under cap: %v", err)
	}
	if err := ValidateCap("image/png", 32, 16); err == nil {
		t.Fatal("expected reject over custom cap")
	}
}
