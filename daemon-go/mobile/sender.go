package mobile

// senderLabel is how a bridge names who sent an item in a list or a title:
// the daemon's label (the name a person reads, the same on every surface,
// #832), else @name, or, with no name recorded, "an agent on <machine>" from
// the daemon's remote parts for one on another machine and "an agent"
// otherwise, as the web and the app say it. Handles keep @name.
func senderLabel(label, name string, remote any) string {
	if label != "" {
		return label
	}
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
