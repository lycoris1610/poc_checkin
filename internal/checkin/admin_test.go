package checkin

import (
	"encoding/json"
	"testing"
)

func TestAnswersText(t *testing.T) {
	as := []Answer{
		{Item: ItemSnapshot{Label: "Tyres OK"}, Value: json.RawMessage(`true`)},
		{Item: ItemSnapshot{Label: "Odometer"}, Value: json.RawMessage(`120345.5`)},
		{Item: ItemSnapshot{Label: "Damage"}, Value: json.RawMessage(`["dent","scratch"]`)},
		{Item: ItemSnapshot{Label: "Note"}, Value: json.RawMessage(`"ไฟท้ายเสีย"`)},
	}
	want := "Tyres OK: yes; Odometer: 120345.5; Damage: dent, scratch; Note: ไฟท้ายเสีย"
	if got := answersText(as); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}
