package checklist

import (
	"encoding/json"
	"strings"
	"testing"
)

func ptr[T any](v T) *T { return &v }

func TestNewItemOptions(t *testing.T) {
	cases := []struct {
		name     string
		itemType string
		options  string
		wantErr  string // substring of the options error; "" = valid
	}{
		{"checkbox no options", TypeCheckbox, ``, ""},
		{"checkbox null options", TypeCheckbox, `null`, ""},
		{"checkbox empty object", TypeCheckbox, `{}`, ""},
		{"checkbox with choices", TypeCheckbox, `{"choices":["a"]}`, "choices not allowed for checkbox"},
		{"text max_length", TypeText, `{"max_length":500}`, ""},
		{"text max_length zero", TypeText, `{"max_length":0}`, "max_length must be between"},
		{"number range", TypeNumber, `{"min":0,"max":100.5}`, ""},
		{"number min > max", TypeNumber, `{"min":10,"max":1}`, "min must not be greater"},
		{"number with photo key", TypeNumber, `{"min_count":1}`, "min_count not allowed for number"},
		{"select ok", TypeSelect, `{"choices":["OK","Damaged"],"multiple":true}`, ""},
		{"select no choices", TypeSelect, `{}`, "choices must list"},
		{"select duplicate", TypeSelect, `{"choices":["OK"," OK "]}`, "listed twice"},
		{"select blank choice", TypeSelect, `{"choices":["OK",""]}`, "each choice must be"},
		{"photo counts", TypePhoto, `{"min_count":1,"max_count":3}`, ""},
		{"photo min > max", TypePhoto, `{"min_count":4,"max_count":3}`, "min_count must not be greater"},
		{"photo max too big", TypePhoto, `{"max_count":21}`, "max_count must be between"},
		{"unknown key", TypeText, `{"maxlength":5}`, "only the keys allowed"},
		{"not an object", TypeText, `[1]`, "only the keys allowed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, errs := newItem(ItemInput{Label: "Tyres", ItemType: tc.itemType, Options: json.RawMessage(tc.options)})
			got := errs["options"]
			if tc.wantErr == "" && got != "" {
				t.Fatalf("unexpected error %q", got)
			}
			if tc.wantErr != "" && !strings.Contains(got, tc.wantErr) {
				t.Fatalf("error %q, want it to contain %q", got, tc.wantErr)
			}
		})
	}
}

func TestNewItemFields(t *testing.T) {
	it, errs := newItem(ItemInput{Label: "  Fuel level  ", ItemType: TypeNumber})
	if len(errs) != 0 {
		t.Fatalf("unexpected errors %v", errs)
	}
	if it.Label != "Fuel level" {
		t.Errorf("label = %q, want trimmed", it.Label)
	}
	if it.SortOrder != -1 {
		t.Errorf("sort_order = %d, want -1 (unset)", it.SortOrder)
	}

	_, errs = newItem(ItemInput{Label: " ", ItemType: "signature", SortOrder: ptr(-1)})
	for _, k := range []string{"label", "item_type", "sort_order"} {
		if errs[k] == "" {
			t.Errorf("want an error for %s, got %v", k, errs)
		}
	}
}

func TestNewItemTrimsChoices(t *testing.T) {
	it, errs := newItem(ItemInput{Label: "Condition", ItemType: TypeSelect,
		Options: json.RawMessage(`{"choices":[" OK ","Damaged"]}`)})
	if len(errs) != 0 {
		t.Fatalf("unexpected errors %v", errs)
	}
	if it.Options.Choices[0] != "OK" {
		t.Errorf("choice = %q, want trimmed", it.Options.Choices[0])
	}
}

func TestApplyItemUpdate(t *testing.T) {
	cur := Item{Label: "Photo of truck", ItemType: TypePhoto, Options: Options{MaxCount: ptr(3)}, SortOrder: 2}

	t.Run("no fields sent is no change", func(t *testing.T) {
		next, errs := applyItemUpdate(cur, UpdateItemInput{})
		if len(errs) != 0 || !sameItem(cur, next) {
			t.Fatalf("want unchanged, got %+v %v", next, errs)
		}
	})
	t.Run("same type is accepted", func(t *testing.T) {
		_, errs := applyItemUpdate(cur, UpdateItemInput{ItemType: ptr(TypePhoto)})
		if len(errs) != 0 {
			t.Fatalf("unexpected errors %v", errs)
		}
	})
	t.Run("type change is refused", func(t *testing.T) {
		_, errs := applyItemUpdate(cur, UpdateItemInput{ItemType: ptr(TypeText)})
		if errs["item_type"] == "" {
			t.Fatal("want an item_type error")
		}
	})
	t.Run("options validated against current type", func(t *testing.T) {
		_, errs := applyItemUpdate(cur, UpdateItemInput{Options: json.RawMessage(`{"choices":["a"]}`)})
		if errs["options"] == "" {
			t.Fatal("want an options error")
		}
	})
	t.Run("null clears options", func(t *testing.T) {
		next, errs := applyItemUpdate(cur, UpdateItemInput{Options: json.RawMessage(`null`)})
		if len(errs) != 0 || next.Options.MaxCount != nil {
			t.Fatalf("want cleared options, got %+v %v", next.Options, errs)
		}
		if sameItem(cur, next) {
			t.Fatal("clearing options should count as a change")
		}
	})
	t.Run("label and order change", func(t *testing.T) {
		next, errs := applyItemUpdate(cur, UpdateItemInput{Label: ptr(" Truck photo "), SortOrder: ptr(0), IsRequired: ptr(true)})
		if len(errs) != 0 {
			t.Fatalf("unexpected errors %v", errs)
		}
		if next.Label != "Truck photo" || next.SortOrder != 0 || !next.IsRequired {
			t.Fatalf("got %+v", next)
		}
		if next.Options.MaxCount == nil {
			t.Fatal("options should be kept when not sent")
		}
	})
}

func TestOptionsJSONOmitsUnset(t *testing.T) {
	b, err := json.Marshal(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "{}" {
		t.Fatalf("got %s, want {}", b)
	}
}
