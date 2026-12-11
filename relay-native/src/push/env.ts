// Lane D: what push needs from the Worker's environment. The relay holds the
// APNs key; daemons only name device tokens. Push is off when none of these
// is set, and misconfigured (refused, named) when only some are.
export interface PushEnv {
	RELAY_DB: D1Database;
	// The .p8 key from Apple: PKCS#8 PEM, or its base64 body on one line.
	APNS_KEY?: string;
	APNS_TEAM_ID?: string;
	APNS_KEY_ID?: string;
	APNS_TOPIC?: string;
	// Tests only: send every push here (a stub) instead of Apple's hosts.
	APNS_ENDPOINT?: string;
}
