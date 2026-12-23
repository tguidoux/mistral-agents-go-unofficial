package sandbox

import (
	"sort"
	"strings"
)

// InstanceTypes are the CPU, memory and disk limits of each Mistral Cloud instance type (Python INSTANCE_TYPES).
var InstanceTypes = map[string][3]string{
	"nano":        {"250m", "256Mi", "2560Mi"},
	"micro":       {"500m", "512Mi", "5Gi"},
	"small":       {"1000m", "1Gi", "10Gi"},
	"medium":      {"2000m", "2Gi", "20Gi"},
	"large":       {"4000m", "4Gi", "40Gi"},
	"xlarge":      {"8000m", "8Gi", "80Gi"},
	"2xlarge":     {"16000m", "16Gi", "160Gi"},
	"eco-nano":    {"100m", "256Mi", "2Gi"},
	"eco-micro":   {"250m", "512Mi", "4Gi"},
	"eco-small":   {"500m", "1Gi", "8Gi"},
	"eco-medium":  {"1000m", "2Gi", "16Gi"},
	"eco-large":   {"2000m", "4Gi", "20Gi"},
	"eco-xlarge":  {"4000m", "8Gi", "20Gi"},
	"eco-2xlarge": {"8000m", "16Gi", "20Gi"},
}

// runtimeMemoryPercent is the share of an instance's memory Node.js's heap and Go may use.
const runtimeMemoryPercent = 75

// InstanceTypeNames lists the instance types, sorted.
func InstanceTypeNames() []string {
	names := make([]string, 0, len(InstanceTypes))
	for name := range InstanceTypes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// WithRuntimeMemoryLimits returns env with Node.js's and Go's memory limits added for instanceType (Python
// with_runtime_memory_limits). A limit env already sets is kept.
func WithRuntimeMemoryLimits(env map[string]string, instanceType string) map[string]string {
	out := make(map[string]string, len(env)+2)
	for key, value := range env {
		out[key] = value
	}
	size, ok := InstanceTypes[instanceType]
	if !ok {
		return out
	}
	limitMiB := mebibytes(size[1]) * runtimeMemoryPercent / 100
	nodeLimit := "--max-old-space-size=" + itoa(limitMiB)
	if current, set := out["NODE_OPTIONS"]; !set {
		out["NODE_OPTIONS"] = nodeLimit
	} else if !strings.Contains(current, "--max-old-space-size") {
		out["NODE_OPTIONS"] = current + " " + nodeLimit
	}
	if _, set := out["GOMEMLIMIT"]; !set {
		out["GOMEMLIMIT"] = itoa(limitMiB) + "MiB"
	}
	return out
}

func mebibytes(quantity string) int {
	if strings.HasSuffix(quantity, "Gi") {
		return atoi(quantity[:len(quantity)-2]) * 1024
	}
	return atoi(strings.TrimSuffix(quantity, "Mi"))
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	negative := n < 0
	if negative {
		n = -n
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	if negative {
		return "-" + string(digits)
	}
	return string(digits)
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}
