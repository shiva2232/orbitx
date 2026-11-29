package peerendpoint

import (
	"encoding/json"
	"math"
	"strings"
)

type Endpoint struct {
	PublicIP   string
	PublicPort int
	PublicKey  string
}

func ApplyFirebaseEvent(data []byte, previous Endpoint) (Endpoint, bool, error) {
	var event map[string]interface{}
	if err := json.Unmarshal(data, &event); err != nil {
		return Endpoint{}, false, err
	}

	value, hasData := event["data"]
	path, hasPath := event["path"].(string)
	if hasData && hasPath {
		if path == "/" {
			target, ok := value.(map[string]interface{})
			if !ok {
				return Endpoint{}, false, nil
			}
			applyObject(&previous, target)
		} else {
			applyField(&previous, strings.TrimPrefix(path, "/"), value)
		}
	} else {
		applyObject(&previous, event)
	}

	if !previous.IsValid() {
		return Endpoint{}, false, nil
	}

	return previous, true, nil
}

func applyObject(endpoint *Endpoint, data map[string]interface{}) {
	for key, value := range data {
		applyField(endpoint, key, value)
	}
}

func applyField(endpoint *Endpoint, path string, value interface{}) {
	switch path {
	case "publicIp":
		if ip, ok := value.(string); ok {
			endpoint.PublicIP = ip
		}
	case "publicPort":
		if port, ok := value.(float64); ok && math.Trunc(port) == port {
			endpoint.PublicPort = int(port)
		}
	case "wireguardPublicKey":
		if publicKey, ok := value.(string); ok {
			endpoint.PublicKey = publicKey
		}
	}
}

func (endpoint Endpoint) IsValid() bool {
	return strings.TrimSpace(endpoint.PublicIP) != "" &&
		endpoint.PublicIP != "0.0.0.0" &&
		endpoint.PublicPort >= 1 && endpoint.PublicPort <= 65535 &&
		strings.TrimSpace(endpoint.PublicKey) != ""
}

func (endpoint Endpoint) ChangedFrom(previous Endpoint) bool {
	return endpoint != previous
}
