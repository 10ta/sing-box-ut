package protocol

const (
	// HeaderLog offers the client's log. In the request: the client's name, the
	// ID of its run, its clock in Unix milliseconds and what it calls the
	// connection, separated by spaces. In the response, any value: the server
	// takes it. Without that, a client sends nothing. A request that ends with
	// "evidence/1" is for records in place of the log (evidence_ut.go); only
	// that as the answer takes them.
	HeaderLog = "Hachimi-Log"

	// URLPathLog takes lines of the log, separated by line feeds, from a client
	// that has authenticated on the same connection and was answered as above.
	URLPathLog = "/log"

	StatusLogOK = 204
)
