package apkparser

import (
	"testing"
)

func TestFormatComponent(t *testing.T) {
	cases := []struct {
		pkg  string
		cls  string
		want string
	}{
		{"com.company.mdm", ".receiver.DeviceAdminReceiver", "com.company.mdm/.receiver.DeviceAdminReceiver"},
		{"com.company.mdm", "com.company.mdm.receiver.DeviceAdminReceiver", "com.company.mdm/.receiver.DeviceAdminReceiver"},
		{"com.company.mdm", "DeviceAdminReceiver", "com.company.mdm/.DeviceAdminReceiver"},
		{"com.company.mdm", "cn.other.sdk.AdminReceiver", "com.company.mdm/cn.other.sdk.AdminReceiver"},
	}

	for _, c := range cases {
		got := formatComponent(c.pkg, c.cls)
		if got != c.want {
			t.Errorf("formatComponent(%q, %q) = %q, want %q", c.pkg, c.cls, got, c.want)
		}
	}
}
