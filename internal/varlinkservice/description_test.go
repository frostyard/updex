package varlinkservice

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/frostyard/updex/v2/updex"
)

var (
	idlComment = regexp.MustCompile(`(?m)^\s*#.*$`)
	idlType    = regexp.MustCompile(`(?s)type (\w+) \((.*?)\n\)`)
)

// TestDescriptionMatchesTheResults compares every type of the interface
// description with the Go type whose JSON the reply carries, in both
// directions: a field that updex adds, renames or makes optional must be
// changed in the description too.
func TestDescriptionMatchesTheResults(t *testing.T) {
	described := map[string]map[string]string{}
	for _, match := range idlType.FindAllStringSubmatch(idlComment.ReplaceAllString(updexDescription, ""), -1) {
		fields := map[string]string{}
		for field := range strings.SplitSeq(match[2], ",") {
			name, kind, _ := strings.Cut(field, ":")
			fields[strings.TrimSpace(name)] = strings.TrimSpace(kind)
		}
		described[match[1]] = fields
	}
	names := map[reflect.Type]string{
		reflect.TypeFor[updex.UpdateFeaturesResult](): "FeatureUpdate",
		reflect.TypeFor[updex.UpdateResult]():         "ComponentUpdate",
		reflect.TypeFor[updex.InactiveTransfer]():     "InactiveTransfer",
		reflect.TypeFor[updex.PendingActivation]():    "PendingActivation",
		reflect.TypeFor[updex.FeatureActionResult]():  "FeatureChange",
		reflect.TypeFor[updex.KeptTransfer]():         "KeptTransfer",
		reflect.TypeFor[updex.FeatureState]():         "FeatureState",
		reflect.TypeFor[updex.ExtensionState]():       "ExtensionState",
	}
	want := map[string]map[string]string{}
	for goType, name := range names {
		want[name] = map[string]string{}
		for field := range goType.Fields() {
			if !field.IsExported() {
				continue
			}
			jsonName, options, _ := strings.Cut(field.Tag.Get("json"), ",")
			if jsonName == "-" {
				continue
			}
			kind := varlinkType(t, names, field.Type)
			if options != "" {
				kind = "?" + kind
			}
			want[name][jsonName] = kind
		}
	}
	if !reflect.DeepEqual(described, want) {
		t.Errorf("the description has the types\n%v\nthe results have\n%v", described, want)
	}
}

func varlinkType(t *testing.T, names map[reflect.Type]string, goType reflect.Type) string {
	t.Helper()
	switch goType.Kind() {
	case reflect.Pointer:
		return varlinkType(t, names, goType.Elem())
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "bool"
	case reflect.Slice:
		return "[]" + varlinkType(t, names, goType.Elem())
	}
	if name := names[goType]; name != "" {
		return name
	}
	t.Fatalf("no varlink type for %v", goType)
	return ""
}

func TestDescriptionHasEveryMethodAndError(t *testing.T) {
	var methods, errs []string
	for line := range strings.Lines(updexDescription) {
		keyword, rest, _ := strings.Cut(line, " ")
		name, _, _ := strings.Cut(strings.TrimSpace(rest), "(")
		switch keyword {
		case "method":
			methods = append(methods, strings.TrimSpace(name))
		case "error":
			errs = append(errs, interfaceName+"."+strings.TrimSpace(name))
		}
	}
	if want := []string{"UpdateFeatures", "EnableFeature", "DisableFeature"}; !reflect.DeepEqual(methods, want) {
		t.Errorf("methods = %v, want %v", methods, want)
	}
	if want := []string{errActivationIncomplete, errUpdateFailed, errExtensionsActive, errFeatureActivationIncomplete, errFeatureChangeFailed, errOperationInProgress}; !reflect.DeepEqual(errs, want) {
		t.Errorf("errors = %v, want %v", errs, want)
	}
}

func TestInterfaceDescriptionsAreServed(t *testing.T) {
	c := serve(t, t.Context(), &Service{})
	for name, want := range map[string]string{interfaceName: updexDescription, serviceInterfaceName: serviceDescription} {
		c.send(`{"method":"org.varlink.service.GetInterfaceDescription","parameters":{"interface":"` + name + `"}}`)
		errorName, parameters := c.receive()
		var p struct{ Description string }
		if err := json.Unmarshal([]byte(parameters), &p); err != nil || errorName != "" {
			t.Fatalf("%s: %s %s (%v)", name, errorName, parameters, err)
		}
		if p.Description != want || !strings.Contains(want, "\ninterface "+name+"\n") {
			t.Errorf("%s: description = %q", name, p.Description)
		}
	}
}
