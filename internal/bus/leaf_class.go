package bus

// The hub tier's JetStream domain and presence bucket, as director's hub
// spells them (director cmd/director-mcp, hubclasses).
const (
	hubAPI            = "$JS.global.API."
	hubPresenceBucket = "GLOBAL_PRESENCE"
	hubDirectorStream = "GLOBAL_TO_DIRECTOR"
)

// hubStreamGrants are the publishes that let a user consume one hub stream,
// acknowledge and delete what it read, and nothing on any other stream.
func hubStreamGrants(stream string) []string {
	return []string{
		hubAPI + "STREAM.INFO." + stream,
		hubAPI + "CONSUMER.CREATE." + stream + ".>",
		hubAPI + "CONSUMER.DURABLE.CREATE." + stream + ".>",
		hubAPI + "CONSUMER.INFO." + stream + ".>",
		hubAPI + "CONSUMER.MSG.NEXT." + stream + ".>",
		hubAPI + "CONSUMER.DELETE." + stream + ".>",
		hubAPI + "STREAM.MSG.DELETE." + stream,
	}
}

// hubPresenceGrants are the publishes that let a user read and watch the hub
// presence bucket and write only the keys under own.
func hubPresenceGrants(own string) []string {
	kv := "KV_" + hubPresenceBucket
	return []string{
		hubAPI + "STREAM.INFO." + kv,
		hubAPI + "DIRECT.GET." + kv + ".>",
		hubAPI + "STREAM.MSG.GET." + kv,
		hubAPI + "CONSUMER.CREATE." + kv + ".>",
		hubAPI + "CONSUMER.INFO." + kv + ".>",
		hubAPI + "CONSUMER.DELETE." + kv + ".>",
		hubAPI + "$KV." + hubPresenceBucket + "." + own + ">",
	}
}

// leafDirectorSeatGrants is the director row of the global-tier grant table
// (director sim/design/global-bus-tier.md section 4.1), which the seat user
// carries beside its local grants on a leaf-director cluster: the seat reaches
// the hub only through this broker's leaf. It sends to any cluster's
// supervisor inbox and reads none of their streams.
//
// These limits stop mistakes. They are not a hard boundary between our own
// users on this broker.
func leafDirectorSeatGrants() (publish, subscribe []string) {
	publish = []string{"global.*.supervisor.inbox", "global.director.>", hubAPI + "INFO"}
	publish = append(publish, hubStreamGrants(hubDirectorStream)...)
	publish = append(publish, hubPresenceGrants("presence.director.")...)
	return publish, []string{"global.director.>"}
}
