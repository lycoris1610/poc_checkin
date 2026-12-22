package site

import (
	"math"
	"testing"

	"github.com/google/uuid"
)

func TestDistance(t *testing.T) {
	// Bangkok (Victory Monument) to Chiang Mai: about 583 km.
	d := DistanceM(13.7650, 100.5383, 18.7883, 98.9853)
	if math.Abs(d-583000) > 5000 {
		t.Fatalf("got %.0f m", d)
	}
	if DistanceM(13.7, 100.5, 13.7, 100.5) != 0 {
		t.Fatal("same point")
	}
}

func TestLocate(t *testing.T) {
	depot := Site{ID: uuid.New(), Name: "Depot", Lat: 13.7000, Lng: 100.5000, RadiusM: 200}
	yard := Site{ID: uuid.New(), Name: "Yard", Lat: 13.7020, Lng: 100.5000, RadiusM: 300} // ~222 m north
	sites := []Site{depot, yard}

	m := Locate(sites, 13.7000, 100.5000, 5)
	if m.Site == nil || m.Site.Name != "Depot" || *m.DistanceM != 0 || m.Status(true) != StatusInside {
		t.Fatalf("at the depot: %+v", m)
	}
	// Inside both: the nearer one wins.
	m = Locate(sites, 13.7015, 100.5000, 5)
	if m.Site == nil || m.Site.Name != "Yard" {
		t.Fatalf("nearer site: %+v", m)
	}
	// 300 m south of the depot: outside, but accuracy 150 m brings it within 200+150.
	south := 13.7000 - 300/111195.0
	if m = Locate(sites, south, 100.5, 5); m.Site != nil || m.Status(true) != StatusOutside || m.Status(false) != StatusNotRequired {
		t.Fatalf("outside: %+v", m)
	}
	if math.Abs(*m.DistanceM-300) > 1 {
		t.Fatalf("distance to nearest: %v", *m.DistanceM)
	}
	if m = Locate(sites, south, 100.5, 150); m.Site == nil {
		t.Fatal("accuracy should count in the user's favour")
	}
	// Accuracy helps at most by the radius: a 5 km fix doesn't make 1 km "inside".
	far := 13.7000 - 1000/111195.0
	if m = Locate([]Site{depot}, far, 100.5, 5000); m.Site != nil {
		t.Fatal("poor accuracy must not put a far location inside")
	}
	if m = Locate(nil, 13.7, 100.5, 5); m.DistanceM != nil || m.Status(true) != StatusOutside {
		t.Fatalf("no sites: %+v", m)
	}
}

func TestInput(t *testing.T) {
	name, lat, lng, r := " Depot ", 13.7, 100.5, 150.0
	in := Input{Name: &name, Lat: &lat, Lng: &lng, RadiusM: &r}
	if errs := in.normalise(true); len(errs) != 0 || *in.Name != "Depot" {
		t.Fatalf("%v", errs)
	}
	bad, small := 95.0, 5.0
	if errs := (&Input{Lat: &bad, RadiusM: &small}).normalise(true); errs["lat"] == "" || errs["radius_m"] == "" || errs["name"] == "" || errs["lng"] == "" {
		t.Fatalf("%v", errs)
	}
	if errs := (&Input{}).normalise(false); len(errs) != 0 {
		t.Fatalf("an empty update is fine: %v", errs)
	}
}
