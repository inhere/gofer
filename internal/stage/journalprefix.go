package stage

// The heads of the `stage` journal lines the flow writes. The consistency report
// (transitionOf) and the flow history (ParseHistoryLine) both read the journal back by
// these, so each head is defined once, here.
const (
	prefixStart    = "stage start:"
	prefixStep     = "stage step:"
	prefixApprove  = "stage approve:"
	prefixBack     = "stage back:"
	prefixBlocked  = "stage blocked"
	prefixDropped  = "stage dropped"
	prefixFinish   = "stage finish:"
	prefixLevel    = "stage level:"
	prefixFeedback = "stage feedback:"
	prefixDispatch = "stage dispatch:"
	// The two heads of a gate that did not let the step go (gateJournal).
	prefixGateNot   = "stage gate not passed"
	prefixGateHuman = "stage gate needs a person"
)
