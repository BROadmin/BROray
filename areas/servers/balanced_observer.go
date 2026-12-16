package servers

import "time"

func balancedProfileObserver(profile Record, entries, outbounds []any, tags map[string]string) (string, map[string]any, *ParseError) {
	name := "observatory"
	if has(profile, "burstObservatory") {
		if has(profile, "observatory") {
			return "", nil, nativeError("observatory.selection")
		}
		name = "burstObservatory"
	}
	if !has(profile, name) {
		return "", nil, nil
	}
	fields := []string{"subjectSelector", "probeURL", "probeInterval", "enableConcurrency"}
	if name == "burstObservatory" {
		fields = []string{"subjectSelector", "pingConfig"}
	}
	config, err := nativeObject(profile[name], name, fields...)
	if err != nil {
		return "", nil, err
	}
	selectors, err := balancedProfileSelectors(config["subjectSelector"], name+".subjectSelector", entries, outbounds, tags)
	if err != nil {
		return "", nil, err
	}
	output := map[string]any{"subjectSelector": selectors}
	if name == "burstObservatory" {
		ping, err := balancedProfilePingConfig(config["pingConfig"])
		if err != nil {
			return "", nil, err
		}
		output["pingConfig"] = ping
		return name, output, nil
	}
	if !balancedProfileProbeURL(config["probeURL"]) {
		return "", nil, nativeError(name + ".probeURL")
	}
	if _, ok := balancedProfileProbeDuration(config["probeInterval"], 10*time.Second, 10*time.Second); !ok {
		return "", nil, nativeError(name + ".probeInterval")
	}
	if value, present := config["enableConcurrency"]; present {
		if _, ok := value.(bool); !ok {
			return "", nil, nativeError(name + ".enableConcurrency")
		}
	}
	for _, key := range fields[1:] {
		if value, present := config[key]; present {
			output[key] = value
		}
	}
	return name, output, nil
}

func balancedProfilePingConfig(raw any) (map[string]any, *ParseError) {
	const path = "burstObservatory.pingConfig"
	ping, err := nativeObject(raw, path, "destination", "connectivity", "interval", "sampling", "timeout", "httpMethod")
	if err != nil {
		return nil, err
	}
	if !balancedProfileProbeURL(ping["destination"]) {
		return nil, nativeError(path + ".destination")
	}
	// This separate Xray connectivity request can go directly from the router.
	if value, present := ping["connectivity"]; present && value != "" {
		return nil, nativeError(path + ".connectivity")
	}
	interval, ok := balancedProfileProbeDuration(ping["interval"], time.Minute, 10*time.Second)
	if !ok {
		return nil, nativeError(path + ".interval")
	}
	if timeout, ok := balancedProfileProbeDuration(ping["timeout"], 5*time.Second, time.Millisecond); !ok || timeout > interval {
		return nil, nativeError(path + ".timeout")
	}
	if value, present := ping["sampling"]; present {
		if count, ok := isInt(value); !ok || count < 0 || count > 10 {
			return nil, nativeError(path + ".sampling")
		}
	}
	if method, present := ping["httpMethod"]; present && !in(asString(method), "GET", "HEAD") {
		return nil, nativeError(path + ".httpMethod")
	}
	return ping, nil
}

func balancedProfileProbeDuration(value any, fallback, lower time.Duration) (time.Duration, bool) {
	if value == nil {
		return fallback, true
	}
	text, ok := value.(string)
	if !ok {
		return 0, false
	}
	duration, err := time.ParseDuration(text)
	return duration, err == nil && duration >= lower
}

func balancedProfileProbeURL(value any) bool {
	if value == nil {
		return true
	}
	// Fixed public health destinations already used by BROray or Xray. A profile
	// cannot configure an arbitrary request origin on the router or the VPN exit.
	switch asString(value) {
	case "https://cp.cloudflare.com/generate_204", "https://www.gstatic.com/generate_204",
		"https://connectivitycheck.gstatic.com/generate_204", "https://www.google.com/generate_204":
		return true
	}
	return value == ""
}
