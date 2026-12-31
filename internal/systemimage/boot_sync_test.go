package systemimage

import (
	"strings"
	"testing"
)

const testPartUUID = "12345678-9abc-4def-abcd-0123456789ab"

func testEFIVar(uuid string) []byte {
	data := []byte{7, 0, 0, 0}
	for i := range len(uuid) {
		data = append(data, uuid[i], 0)
	}
	return append(data, 0, 0)
}

func TestParseLoaderDevicePartUUID(t *testing.T) {
	valid := testEFIVar(testPartUUID)
	wide := testEFIVar(testPartUUID)
	wide[5] = 1
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{name: "UTF-16LE with EFI attributes and terminator", data: valid, want: testPartUUID},
		{name: "uppercase normalizes to udev name", data: testEFIVar(strings.ToUpper(testPartUUID)), want: testPartUUID},
		{name: "no terminator", data: valid[:len(valid)-2], want: testPartUUID},
		{name: "truncated", data: valid[:len(valid)-3]},
		{name: "not a UTF-16 ASCII code unit", data: wide},
		{name: "trailing garbage", data: append(testEFIVar(testPartUUID), 1)},
		{name: "not a UUID", data: testEFIVar("/" + testPartUUID[1:])},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseLoaderDevicePartUUID(tc.data)
			if got != tc.want || (err == nil) != (tc.want != "") {
				t.Errorf("parsed %q, err %v, want %q", got, err, tc.want)
			}
		})
	}
}
