// Package reqbodytest holds the request bodies on which the tests compare the
// shortcuts of reqbody with upstream's code.
package reqbodytest

import "strings"

// CacheControl is the marker most of the bodies use.
const CacheControl = `"cache_control":{"type":"ephemeral"}`

const cc = CacheControl

// Pad is text long enough that a body with it is worth shortening.
var Pad = strings.Repeat(`moving \"it\" costs a turn.\n\\ `, 170)

// Bodies returns request bodies of many shapes, ordinary and odd ones, valid and
// malformed, most of them in the format of the Messages API.
func Bodies() []string {
	var out []string
	blocks := []string{
		`{"type":"text","text":"` + Pad + `"}`,
		`{"type":"text","text":""}`,
		`{"type":"text","text":"x",` + cc + `}`,
		`{"text":"x","type":"text","cache_control":null}`,
		`{"type":"thinking","thinking":"t","signature":"good"}`,
		`{"type":"thinking","thinking":"t","signature":"b\u0061d"}`,
		`{"type":"thinking","thinking":"t"}`,
		`{"type":"redacted_thinking","data":"d"}`,
		`{"type":"tool_use","id":"toolu_1","name":"n","input":{"a":[1,{"b":"}]"}],"evict_on_complete":1}}`,
		`{"type":"tool_use","id":"bad id","name":"n","input":{},"signature":"s"}`,
		`{"type":"tool_use","id":"es\u0063","name":"n","input":{}}`,
		`{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"advisor_redacted_result"}]}`,
		`{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"\u0061dvisor_redacted_result"}]}`,
		`{"type":"tool_result","tool_use_id":7,"content":"advisor_redacted_result"}`,
		`{"type":"server_tool_use","id":"s","name":"advisor"}`,
		`{"type":"web_search_tool_result","content":[]}`,
		`{"type":"tool_addition","tool":{"type":"tool_definition"}}`,
		`{"type":"evict_on_complete"}`,
		`{ "type" : "text" , "text" : "\\" , "cache_control" : { "type" : "ephemeral" , "ttl" : "1h" } }`,
		`{}`,
		// Out of the ordinary.
		`{"type":"text","type":"thinking","signature":"x"}`,
		`{"ty\u0070e":"thinking","signature":"x"}`,
		`{"type":"Thinking"}`,
		`{"type":" thinking "}`,
		`{"type":3}`,
		`"text"`,
		`null`,
		`{"type":"text",` + cc + `,` + cc + `}`,
	}
	message := func(content string) string { return `{"role":"user","content":` + content + `}` }
	list := []string{`[]`, `{}`, `null`, `"x"`, `[1]`, ` [ ] `, `[{"role":"user","content":"` + Pad + `"}]`,
		`[{"role":"system","content":"s"},{"role":"user","content":"` + Pad + `"},{"role":"system","content":[],"output_config":{"effort":"low"}}]`,
		`[` + message(`"a"`) + `,` + message(`"b"`) + `,` + message(`"`+Pad+`"`) + `,{"role":"system","content":"mid"},` + message(`[{"type":"text","text":"c",`+cc+`}]`) + `,` + message(`"d"`) + `,` + message(`"e"`) + `,` + message(`"f"`) + `]`,
		`[{"role":"System","content":"s"}]`, `[{"role":"user"}]`, `[{}]`, `[{"role":"user","content":null}]`, `[{"role":"user","content":{"type":"text"}}]`,
		`[{"role":"user","content":"a","content":[` + blocks[2] + `]}]`, `[{"role":"user","\u0063ontent":[` + blocks[2] + `]}]`}
	for i, b := range blocks {
		list = append(list, `[`+message(`[`+b+`]`)+`]`, `[`+message(`"`+Pad+`"`)+`,`+message(`[`+b+`,`+blocks[(i+5)%len(blocks)]+`]`)+`,`+message(`"z"`)+`]`)
	}
	rest := []string{
		``,
		`,"system":[{"type":"text","text":"s",` + cc + `}],"tools":[{"name":"a"},{"name":"b",` + cc + `}]`,
		`,"system":"s","tools":{"a":{` + cc + `}},` + cc,
		`,"messages":[{"role":"user","content":[` + blocks[2] + `]}]`,
		`,"syst\u0065m":[]`,
		`,"tools":[1,{` + cc + `}]`,
		`,"tools":[{"name":"a","description":"` + Pad + `","input_schema":{"type":"object","x":[1]},` + cc + `},{"input_schema":null,"description":7,"type":"t","defer_loading":true}]`,
		`,"tools":[{"name":"a","description":"bad \q ` + Pad + `"}]`,
		`,"tools":[{"name":"a","input_schema":{"evict_on_complete":"` + Pad + `"}}]`,
		`,"max_tokens":1`,
		`,"output_config":{"format":{}}`,
		`,"thinking":{"type":"adaptive"},"output_config":{"effort":"high"},"service_tier":"x","generate":false,"thinking":{"type":"enabled"}`,
		`,"thinking":{"type":"adaptive"},"output_config":{"effort":"high"},"service_tier":"x","generate":false`,
	}
	for i, m := range list {
		for j, r := range rest {
			if i > 20 && j > 2 && (i+j)%4 != 0 {
				continue
			}
			out = append(out, `{"model":"m","messages":`+m+r+`}`, "\n { \"max_tokens\" : 5 , \"messages\" :"+m+r+" } \n")
		}
	}
	ok := `{"model":"m","messages":[` + message(`[`+blocks[0]+`]`) + `]}`
	return append(out, ``, ` `, `{}`, `[]`, `7`, `"x"`, `{`, `{"a"`, `{"a":}`, `{"a":1,}`, `{"messages":[}`, `{"messages":[{]}`, `{"7":1,"messages":[]}`, `{"a.b":1,"messages":[]}`,
		ok[:len(ok)-3], ok+`x`, ok+ok, strings.Replace(ok, `costs`, `\q`, 1), strings.Replace(ok, `costs`, "\x02", 1), strings.Replace(ok, `"model"`, `"input":[{"type":"configuration_update","reasoning":{"effort":"low"}},{"type":"message","content":"`+Pad+`"},{"type":7},{"role":"user"}],"model"`, 1))
}

// Settings returns bodies for the other formats, each with a long conversation
// around settings in every place where they are read.
func Settings() []string {
	conversations := []string{
		`"messages":[{"role":"system","content":"s"},{"role":"user","content":"` + Pad + `"},{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"n","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c","content":"r"}]`,
		`"messages":[{"role":"user","content":"` + Pad + `"},{"role":" System ","content":"x","output_config":{"effort":" LOW "}},{"role":"system","output_config":{"effort":"max"}},{"role":"system","output_config":{"effort":""}}]`,
		`"input":"` + Pad + `"`,
		`"input":[{"role":"user","content":"` + Pad + `"},{"type":"configuration_update","reasoning":{"effort":"high"}},{"type":"configuration_update","reasoning":{"effort":" "}},{"type":"function_call","name":"n","arguments":"{}","call_id":"c"}]`,
		`"input":[{"type":"message","role":"user","content":"` + Pad + `"},{"type":"configuration\u005fupdate","reasoning":{"effort":"none"}},{"type":"message","reasoning":{"effort":"low"}},7]`,
		`"input":[{"type":"message","type":"configuration_update","reasoning":{"effort":"low"},"content":"` + Pad + `"}]`,
		`"input":[{"type":"message","content":"` + Pad + `"}],"input":[{"type":"configuration_update","reasoning":{"effort":"low"}}]`,
		`"contents":[{"role":"user","parts":[{"text":"` + Pad + `"}]}]`,
		`"request":{"contents":[{"parts":[{"text":"` + Pad + `"}]}],"service_tier":"flex","generationConfig":{"thinkingConfig":{"includeThoughts":true,"thinkingBudget":100}}}`,
	}
	settings := []string{
		``,
		`"thinking":{"type":"adaptive"}`,
		`"thinking":{"type":"adaptive","display":"summarized"},"output_config":{"effort":"high"}`,
		`"thinking":{"type":"enabled","budget_tokens":2048,"display":"omitted"}`,
		`"thinking":{"type":"between_tools"}`,
		`"thinking":{"type":"disabled"},"output_config":{"effort":"high"}`,
		`"thinking":null,"output_config":{"effort":"none"}`,
		`"thinking":"x","thinking.type":"adaptive"`,
		`"thinking":{"budget_tokens":1},"thinking":{"type":"adaptive"},"output_config":{"effort":"low"}`,
		`"th\u0069nking":{"type":"adaptive","display":"summarized"},"output_config":{"effort":"low"}`,
		`"reasoning":{"effort":"xhigh","summary":"auto"},"service_tier":" priority ","generate":false`,
		`"reasoning":{"effort":"low","generate_summary":"detailed","summary":null},"generate":"false"`,
		`"reasoning":{"summary":"none","enabled":false,"exclude":true},"reasoning_effort":"medium"`,
		`"reasoning_effort":"none","include_reasoning":true`,
		`"extra_body":{"google":{"thinking_config":{"include_thoughts":true,"thinking_level":"high"}}}`,
		`"generationConfig":{"thinkingConfig":{"includeThoughts":true,"thinkingLevel":"high"}}`,
		`"generation_config":{"thinking_config":{"include_thoughts":false,"thinking_budget":0},"thinking_summaries":"auto","thinking_level":"low"}`,
		`"interaction":{"service_tier":"flex"},"service_tier":7`,
	}
	var out []string
	for i, c := range conversations {
		for j, s := range settings {
			body := `{"model":"m",` + c
			if s != "" {
				body += `,` + s
			}
			body += `,"tools":[{"name":"` + strings.Repeat("d", 200) + `","thinking":{"type":"disabled"}}],"instructions":"i","system":[{"type":"text","text":"s"}]}`
			out = append(out, body)
			switch (i + j) % 6 {
			case 0:
				out = append(out, strings.Replace(body, `costs`, `\q`, 1))
			case 1:
				out = append(out, body[:len(body)-1])
			case 2:
				out = append(out, "\n"+strings.ReplaceAll(body, `":`, `" : `)+" ")
			}
		}
	}
	return out
}
