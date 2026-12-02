package observability

// MetaCarrier adapts the MCP per-request `_meta` map to the OpenTelemetry
// propagation carrier used for W3C traceparent/tracestate/baggage.
type MetaCarrier map[string]any

// Get returns the first string value for key.
func (c MetaCarrier) Get(key string) string {
	value, ok := c[key]
	if !ok {
		return ""
	}
	text, ok := value.(string)
	if !ok {
		return ""
	}
	return text
}

// Set stores a string value.
func (c MetaCarrier) Set(key, value string) {
	c[key] = value
}

// Keys lists the keys present in the carrier.
func (c MetaCarrier) Keys() []string {
	keys := make([]string, 0, len(c))
	for key := range c {
		keys = append(keys, key)
	}
	return keys
}

// MetaFromRequest extracts the `_meta` map from a generic params value. It
// accepts both the typed Go value and the JSON-decoded map form.
func MetaFromRequest(params any) MetaCarrier {
	getter, ok := params.(interface{ GetMeta() map[string]any })
	if !ok {
		return nil
	}
	meta := getter.GetMeta()
	if meta == nil {
		return nil
	}
	return MetaCarrier(meta)
}
