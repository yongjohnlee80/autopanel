package memory

import "strings"

// A stack's service is kept under its stack's id as well: a stack that is made
// again under its name is another, and begins its own history.
const servicePrefix = "service:"

// Service is the component of a stack's service.
func Service(stack, service, id string) string {
	return servicePrefix + stack + "/" + service + "@" + id
}

// Parts is what Service was made of; ok is false for AutoPanel's own.
func Parts(component string) (stack, service, id string, ok bool) {
	rest, ok := strings.CutPrefix(component, servicePrefix)
	if !ok {
		return "", "", "", false
	}
	name, id, _ := strings.Cut(rest, "@")
	stack, service, ok = strings.Cut(name, "/")
	return stack, service, id, ok
}
