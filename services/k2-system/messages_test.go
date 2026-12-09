package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestPlatformErrorsAreReadyToDisplay(t *testing.T) {
	var p platform
	methods := map[string]method{}
	p.register(methods)
	for _, test := range []struct{ name, params, code, message string }{
		{"usb.format", `{}`, "confirmation_required", "Confirm that you want to erase the USB drive before formatting it."},
		{"timezone.set", `{"zone":"../missing"}`, "invalid_params", "Choose an available time zone."},
		{"backlight.set", `{"percent":101}`, "invalid_params", "Choose on, off, or a brightness from 0 to 100 percent."},
		{"web.set", `{"id":"unknown"}`, "invalid_params", "Choose Fluidd or Mainsail."},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := methods[test.name](context.Background(), json.RawMessage(test.params))
			if err == nil || err.Code != test.code || err.Message != test.message {
				t.Fatalf("response = %v, want %s: %s", err, test.code, test.message)
			}
		})
	}
}

func TestBackendFailureDoesNotExposePrivateDetails(t *testing.T) {
	_, err := apiResult(nil, errors.New("private backend output"))
	if err.Code != "operation_failed" || err.Message != "The system could not complete this operation. Try again." {
		t.Fatalf("unsafe or unreadable backend failure: %v", err)
	}
}
