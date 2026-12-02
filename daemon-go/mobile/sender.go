package mobile

// senderLabel is how a bridge names who sent an item: @name, or, with no
// name recorded, "an agent on <machine>" from the daemon's remote parts for
// one on another machine and "an agent" otherwise, as the web and the app
// say it.
func senderLabel(name string, remote any) string {
	if name != "" {
		return "@" + name
	}
	if r, _ := remote.(map[string]any); textField(r, "machine") != "" {
		return "an agent on " + textField(r, "machine")
	}
	return "an agent"
}

func firstNonNil(values ...any) any {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}
