package adapter

import (
	"regexp"
	"slices"
	"strings"

	"github.com/kubebao/openbao-operator-client/evidence"
)

const configExportVersion = "config.kubebao.org/export/v1alpha1"

var configTime = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{1,9})?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

// time.Parse accepts out-of-range zone offsets such as -24:00. Do not let
// normalization turn an invalid timestamp into a recent observation.
func configTimestamp(raw map[string]any, path ...string) evidence.Timestamp {
	value := timestamp(raw, path...)
	if value.Value != nil && (!configTime.MatchString(required(raw, path...)) || value.Validate() != nil) {
		return evidence.Timestamp{State: evidence.ValueInvalid}
	}
	return value
}

// A selection or comparison with additional fields can carry constraints this
// adapter cannot check. Kubernetes resources themselves remain open projections.
func onlyConfigFields(object map[string]any, allowed ...string) bool {
	for key := range object {
		if !slices.Contains(allowed, key) {
			return false
		}
	}
	return true
}

func configConnectionName(parent map[string]any) (string, error) {
	ref, state := objectAt(parent, "connectionRef")
	name, kind := required(ref, "name"), required(ref, "kind")
	if state != evidence.ObjectReported || kind == "" || !evidence.ValidConfigName(name) {
		return "", &ProjectionError{Code: CodeInvalidInput}
	}
	if kind != "OpenBaoConnection" || !onlyConfigFields(ref, "kind", "name") {
		return "", &ProjectionError{Code: CodeUnsupportedContract}
	}
	return name, nil
}

// ProjectConfigInventory decodes the single-policy export format. It never retains exclusion
// details, credentials, policy contents or an unrecognized resource kind.
func ProjectConfigInventory(raw []byte, limits ProjectionLimits) (evidence.ConfigInventory, error) {
	root, err := decodeObject(raw, limits)
	if err != nil {
		return evidence.ConfigInventory{}, err
	}
	version := required(root, "schemaVersion")
	if version == "" {
		return evidence.ConfigInventory{}, &ProjectionError{Code: CodeInvalidInput}
	}
	scope, _ := objectAt(root, "scope")
	if version != configExportVersion || !onlyConfigFields(scope, "policy", "openBaoNamespace") ||
		!onlyConfigFields(root, "schemaVersion", "sourceClusterID", "exportedAt", "scope", "connectionRef",
			"complete", "items", "skipped", "omissions", "failedReads") {
		return evidence.ConfigInventory{}, &ProjectionError{Code: CodeUnsupportedContract}
	}
	connection, err := configConnectionName(root)
	if err != nil {
		return evidence.ConfigInventory{}, err
	}
	id, hasID := root["sourceClusterID"].(string)
	i := evidence.ConfigInventory{
		SourceClusterID: id,
		ConnectionName:  connection,
		Policy:          required(scope, "policy"),
		Items:           []evidence.PolicyMapping{},
	}
	exported := configTimestamp(root, "exportedAt")
	complete, hasComplete := root["complete"].(bool)
	ns, hasNamespace := scope["openBaoNamespace"].(string)
	// A failed sys/health read produces an incomplete export with an empty cluster ID.
	if !hasComplete || !hasNamespace || !evidence.ValidOpenBaoNamespace(ns) || exported.Value == nil ||
		!hasID || (complete || id != "") && !evidence.ValidConfigID(id) || evidence.PolicyPath(i.Policy) == "" {
		return evidence.ConfigInventory{}, &ProjectionError{Code: CodeInvalidInput}
	}
	i.ExportedAt, i.Complete, i.OpenBaoNamespace = *exported.Value, complete, ns
	return configCoverage(root, i, limits.MaxEntries)
}

func configCoverage(root map[string]any, i evidence.ConfigInventory, limit int) (evidence.ConfigInventory, error) {
	items, ok := root["items"].([]any)
	if !ok {
		return evidence.ConfigInventory{}, &ProjectionError{Code: CodeInvalidInput}
	}
	if len(items) > limit {
		return evidence.ConfigInventory{}, &ProjectionError{Code: CodeProjectionLimit}
	}
	for _, entry := range items {
		mapping, err := policyMapping(entry)
		if err != nil {
			return evidence.ConfigInventory{}, err
		}
		i.Items = append(i.Items, mapping)
	}
	for _, field := range []struct {
		key   string
		count *int
	}{{"skipped", &i.Skipped}, {"omissions", &i.Omissions}, {"failedReads", &i.FailedReads}} {
		values, ok := root[field.key].([]any)
		if len(values) > limit {
			return evidence.ConfigInventory{}, &ProjectionError{Code: CodeProjectionLimit}
		}
		if !ok || !validExclusions(values) {
			return evidence.ConfigInventory{}, &ProjectionError{Code: CodeInvalidInput}
		}
		*field.count = len(values)
	}
	return i, nil
}

func validExclusions(values []any) bool {
	for _, value := range values {
		name, ok := value.(string)
		if !ok || !evidence.ValidText(name, evidence.MaxNameLength) {
			return false
		}
	}
	return true
}

func policyMapping(entry any) (evidence.PolicyMapping, error) {
	item, ok := entry.(map[string]any)
	version, kind := required(item, "apiVersion"), required(item, "kind")
	if !ok || version == "" || kind == "" {
		return evidence.PolicyMapping{}, &ProjectionError{Code: CodeInvalidInput}
	}
	if version != string(ConfigV1Alpha1) || kind != "OpenBaoPolicy" ||
		!onlyConfigFields(item, "apiVersion", "kind", "namespace", "name", "path") {
		return evidence.PolicyMapping{}, &ProjectionError{Code: CodeUnsupportedContract}
	}
	mapping := evidence.PolicyMapping{Namespace: required(item, "namespace"), Name: required(item, "name"), Path: required(item, "path")}
	if !evidence.ValidConfigName(mapping.Name) || !evidence.ValidConfigNamespace(mapping.Namespace) ||
		!canonicalPolicyPath(mapping.Path) {
		return evidence.PolicyMapping{}, &ProjectionError{Code: CodeInvalidInput}
	}
	return mapping, nil
}

func canonicalPolicyPath(path string) bool {
	return path != "" && path == evidence.PolicyPath(strings.TrimPrefix(path, "sys/policies/acl/"))
}
