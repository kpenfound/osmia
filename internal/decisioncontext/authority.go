package decisioncontext

// AuthorityReason explains the owner/factory division of responsibility.
const AuthorityReason = "the owner answers for what the project becomes and what ships, and engineering detail inside what the owner ratified should not wait on the owner."

// Authority states the existing owner/factory division for the workstream.
func Authority(planned bool) string {
	if planned {
		return "The owner controls intent, constraints and publication. The factory controls engineering choices and recorded plan revisions within that intent."
	}
	return "The owner controls intent, constraints and publication. The factory controls engineering choices within that intent."
}

// DecisionAuthority states authority, dissent and delegation for a judgment.
// Gate-specific criteria still describe which offered decisions are applicable.
func DecisionAuthority(planned bool) string {
	return Authority(planned) + " Advisory engineering disagreement does not require unanimity. Owner and charter objections remain binding until disposed of through an authorized existing path. Explicit owner holds and rulings remain in force. Existing delegation to Jev, including decisions at the owner threshold, remains in force; these rules neither expand nor withdraw it. A recommendation is evidence of a recommendation, not independent authorization. Substantive uncertainty or incomplete required evidence calls for the existing fallback or deferral path."
}
