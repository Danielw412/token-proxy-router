package thinking

import "github.com/router-for-me/CLIProxyAPI/v8/internal/tpr/reqbody"

// tprHasSummaryConfig reports whether body, if it is valid JSON, has a summary
// setting. Most have none, and then there is no need to validate all of it: an
// invalid body has none either.
func tprHasSummaryConfig(body []byte, normalized string) bool {
	return extractSummaryConfigFromGetter(reqbody.Reader(body), normalized) != SummaryConfig{}
}
