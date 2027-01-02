package memory

import "testing"

func TestAComponentsNameComesApartAgain(t *testing.T) {
	if stack, service, id, ok := Parts(Service("shop", "west-http", "a1")); !ok || stack != "shop" || service != "west-http" || id != "a1" {
		t.Errorf("%q %q %q %v", stack, service, id, ok)
	}
	for _, own := range []string{"core", "service:shop"} {
		if _, _, _, ok := Parts(own); ok {
			t.Errorf("%q is taken for a stack's service", own)
		}
	}
}
