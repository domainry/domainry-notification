package architecture_test

import (
	"errors"
	"testing"

	notification "github.com/domainry/domainry-notification/internal/domain/notification/model"
)

func TestModuleOwnedIdentityValues(t *testing.T) {
	tenant, err := notification.NewTenantID(" tenant-1 ")
	if err != nil || tenant.String() != "tenant-1" {
		t.Fatalf("tenant=%q err=%v", tenant, err)
	}
	user, err := notification.NewUserID(" user-1 ")
	if err != nil || user.String() != "user-1" {
		t.Fatalf("user=%q err=%v", user, err)
	}
	if _, err := notification.NewTenantID(" "); !errors.Is(err, notification.ErrTenantIDRequired) {
		t.Fatalf("tenant error=%v", err)
	}
	if _, err := notification.NewUserID(""); !errors.Is(err, notification.ErrUserIDRequired) {
		t.Fatalf("user error=%v", err)
	}
}
