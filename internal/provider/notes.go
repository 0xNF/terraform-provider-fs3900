package provider

// Appended to the description of resources whose settings were only ever
// configured on the tested switch, never seen doing their job: the test
// ports had no link, and no multicast, attack traffic, CPU load or alarm
// condition was produced. Keep in step with "Still assumptions" in
// AGENTS.md.
const configOnlyNote = " Checked on the tested firmware only as configuration: the switch accepts, prints and removes these settings. " +
	"Their effect was not observed."

// Description of the computed `id` attribute most resources carry.
const idDescription = "Identifier of this resource in the state, set by the provider."
