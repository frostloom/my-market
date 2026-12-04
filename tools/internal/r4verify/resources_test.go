package r4verify

import "testing"

func TestValidateDSNRefusesLiveTargets(t *testing.T) {
	for _, dsn := range []string{"root:x@tcp(127.0.0.1:3307)/ai_gateway", "root:x@tcp(devmarket:3306)/ai_gateway", "root:x@tcp(localhost:23307)/ai_gateway", "root:x@tcp(127.0.0.1:23307)/market"} {
		if ValidateDSN(dsn, "ai_gateway", 23307) == nil {
			t.Fatal("live/mismatched DSN accepted")
		}
	}
	if e := ValidateDSN("root:x@tcp(127.0.0.1:23307)/ai_gateway", "ai_gateway", 23307); e != nil {
		t.Fatal(e)
	}
}
