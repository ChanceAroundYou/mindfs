package fold

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode"
)

// First-forward categories. A category is recorded in the pointer card and the
// ledger, so it uses stable snake_case names.
const (
	FirstForwardLargeJSON       = "large_json"
	FirstForwardTestBuildOutput = "test_build_output"
	FirstForwardRepeatedLog     = "repeated_log"
	FirstForwardRepeatedListing = "repeated_grep_listing"
	FirstForwardRepeatedContent = "repeated_content"

	// Preserved categories describe content the pass deliberately leaves
	// verbatim on first forward. Historical eligibility is separate.
	FirstForwardPreserveUser     = "user_requested_full"
	FirstForwardPreserveSource   = "source_code"
	FirstForwardPreserveProof    = "math_proof"
	FirstForwardPreserveResearch = "research_data"
	FirstForwardPreserveUnknown  = "uncertain_content"
	FirstForwardPreserveError    = "error_context"
	FirstForwardPreserveReadback = "archive_readback"
)

// Fallback reasons recorded in the ledger when a block is kept verbatim.
const (
	FirstForwardFallbackBelowThreshold = "below_threshold"
	FirstForwardFallbackDecode         = "decode_failed"
	FirstForwardFallbackAlreadyFolded  = "already_folded"
	FirstForwardFallbackArchive        = "archive_failed"
	FirstForwardFallbackNotSmaller     = "not_smaller"
	FirstForwardFallbackUnsupported    = "unsupported_block"
)

// FirstForwardDecision is the deterministic classification of one block.
type FirstForwardDecision struct {
	Safe     bool
	Category string
	// Preserve is non-empty when the block is kept verbatim; it is one of the
	// FirstForwardPreserve* categories.
	Preserve string
	Reason   string
	Lines    int
	Unique   int
}

// ClassifyFirstForward decides whether a tool-result text is safe to compact
// on first forward. It is deliberately conservative: only recognisable
// structured or repetitive output qualifies, and anything uncertain stays
// verbatim.
func ClassifyFirstForward(text, userText, toolName, inputSummary string) FirstForwardDecision {
	lines := countLines(text)
	decision := FirstForwardDecision{Lines: lines}
	if strings.HasPrefix(strings.TrimSpace(text), PointerMarker) {
		decision.Preserve = FirstForwardPreserveUnknown
		decision.Reason = FirstForwardFallbackAlreadyFolded
		return decision
	}
	if UserRequestsFullContent(userText) {
		decision.Preserve = FirstForwardPreserveUser
		decision.Reason = FirstForwardPreserveUser
		return decision
	}
	if looksLikeMathProof(text) {
		decision.Preserve = FirstForwardPreserveProof
		decision.Reason = FirstForwardPreserveProof
		return decision
	}
	if looksLikeResearchData(text, inputSummary) {
		decision.Preserve = FirstForwardPreserveResearch
		decision.Reason = FirstForwardPreserveResearch
		return decision
	}
	// A file extension can also occur in a build log or data export.
	// Stronger protection must win over the temporary source exemption.
	if looksLikeSourceCode(text, inputSummary) {
		reason := FirstForwardPreserveSource
		if _, _, isJSON := classifyStructuredJSON(text); isJSON {
			reason = FirstForwardPreserveResearch
		} else if failureContextHidden(text) {
			reason = FirstForwardPreserveError
		}
		decision.Preserve, decision.Reason = reason, reason
		return decision
	}
	if safeJSON, researchJSON, isJSON := classifyStructuredJSON(text); isJSON {
		if researchJSON {
			decision.Preserve = FirstForwardPreserveResearch
			decision.Reason = FirstForwardPreserveResearch
			return decision
		}
		if failureContextHidden(text) {
			decision.Preserve = FirstForwardPreserveError
			decision.Reason = FirstForwardPreserveError
			return decision
		}
		if safeJSON {
			decision.Safe = true
			decision.Category = FirstForwardLargeJSON
			return decision
		}
		decision.Preserve = FirstForwardPreserveUnknown
		decision.Reason = FirstForwardPreserveUnknown
		return decision
	}
	if failureContextHidden(text) {
		decision.Preserve = FirstForwardPreserveError
		decision.Reason = FirstForwardPreserveError
		return decision
	}
	if looksLikeTestBuildOutput(text, inputSummary) {
		decision.Safe = true
		decision.Category = FirstForwardTestBuildOutput
		return decision
	}
	unique := uniqueNormalizedLines(text)
	decision.Unique = unique
	if looksLikeListingTool(toolName, inputSummary) && lines >= 8 && listingRepeated(text, unique) {
		decision.Safe = true
		decision.Category = FirstForwardRepeatedListing
		return decision
	}
	if lines >= 6 && logRepeated(text) {
		decision.Safe = true
		decision.Category = FirstForwardRepeatedLog
		return decision
	}
	if lines >= 6 && repeatedContentSections(text) >= 2 {
		decision.Safe = true
		decision.Category = FirstForwardRepeatedContent
		return decision
	}
	decision.Preserve = FirstForwardPreserveUnknown
	decision.Reason = FirstForwardPreserveUnknown
	return decision
}

// UserRequestsFullContent detects an explicit request for complete or verbatim
// tool output in the latest user message. Detection is intentionally lexical
// and bilingual; when in doubt it errs toward preserving the original.
func UserRequestsFullContent(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	lower := strings.ToLower(text)
	english := []string{
		"full content", "full output", "whole output", "entire output",
		"complete output", "verbatim", "do not summarize", "don't summarize",
		"do not truncate", "don't truncate", "do not compress", "don't compress",
		"no summary", "without summarizing", "without truncating",
		"all lines", "entire file", "full file", "full text", "raw output",
		"keep it intact", "keep everything intact", "show the full",
		"from start to finish", "word for word", "without omitting",
		"do not omit", "don't omit", "keep the whole", "complete log",
	}
	for _, phrase := range english {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	chinese := []string{
		"完整内容", "完整输出", "完整原文", "保留全文", "保留原文", "全量内容",
		"全部内容", "全部输出", "不要省略", "不要精简", "不要截断", "不要压缩",
		"不要摘要", "别精简", "别截断", "别省略", "逐字", "原样输出", "原样保留",
		"原文输出", "给我完整的", "展示全部", "完整保留",
		"一字不漏", "一字不差", "从头到尾", "完整日志", "原始日志",
		"原始内容", "全部发给我", "全部发我", "不要删减", "别删减",
		"不要删", "无需省略", "无须省略", "全文输出", "全文保留",
		"请给出全文", "完整地发", "全部原始",
	}
	for _, phrase := range chinese {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

func containsSummaryExtension(summary string, extensions []string) bool {
	for _, ext := range extensions {
		for search := 0; search < len(summary); {
			offset := strings.Index(summary[search:], ext)
			if offset < 0 {
				break
			}
			end := search + offset + len(ext)
			if end == len(summary) || !isExtensionContinue(summary[end]) {
				return true
			}
			search += offset + 1
		}
	}
	return false
}

func isExtensionContinue(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') || b == '_' || b == '.' || b == '-'
}

func looksLikeSourceCode(text, inputSummary string) bool {
	summary := strings.ToLower(inputSummary)
	if containsSummaryExtension(summary, sourceExtensions) {
		return true
	}
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "#!") && strings.Contains(trimmed, "\n") {
		return true
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 400 {
		lines = lines[:400]
	}
	strong := 0
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		for _, prefix := range sourceLinePrefixes {
			if strings.HasPrefix(line, prefix) {
				strong++
				break
			}
		}
	}
	if strong >= 3 {
		return true
	}
	if len(lines) > 0 && strong >= 1 && strong*8 >= len(lines) {
		return true
	}
	return false
}

var sourceExtensions = []string{
	".go", ".py", ".js", ".jsx", ".ts", ".tsx", ".rs", ".java", ".kt",
	".c", ".h", ".cc", ".cpp", ".hpp", ".cs", ".rb", ".php", ".swift",
	".scala", ".vue", ".svelte", ".sh", ".bash", ".zsh", ".sql",
	".css", ".scss", ".less", ".proto", ".graphql",
}

var sourceLinePrefixes = []string{
	"package ", "func ", "import (", "import \"", "from ", "def ",
	"class ", "public ", "private ", "protected ", "export ",
	"const ", "let ", "var ", "interface ", "type ", "struct ",
	"#include", "using namespace", "module ", "impl ", "trait ",
	"function ", "async function", "return ", "=>", "if (", "for (",
	"</", "<div", "<script",
}

func looksLikeMathProof(text string) bool {
	lower := strings.ToLower(text)
	strong := []string{
		"\\begin{proof}", "\\begin{theorem}", "\\begin{lemma}", "q.e.d",
		"∎", "⊢", "proof:", "theorem:", "lemma:", "证明", "定理", "引理",
		"证毕", "得证",
	}
	for _, marker := range strong {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func looksLikeResearchData(text, inputSummary string) bool {
	summary := strings.ToLower(inputSummary)
	if containsSummaryExtension(summary, researchExtensions) {
		return true
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) < 6 {
		return false
	}
	sample := lines
	if len(sample) > 80 {
		sample = sample[:80]
	}
	numericRows := 0
	nonEmpty := 0
	for _, line := range sample {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		nonEmpty++
		if numericTableRow(line) {
			numericRows++
		}
	}
	return nonEmpty >= 5 && numericRows >= 4 && numericRows*5 >= nonEmpty*3
}

var researchExtensions = []string{
	".csv", ".tsv", ".parquet", ".feather", ".arrow", ".h5", ".hdf5",
	".nc", ".fasta", ".fa", ".fastq", ".fq", ".bam", ".sam", ".vcf",
	".xlsx", ".xls", ".sav", ".dta",
}

func numericTableRow(line string) bool {
	fields := strings.FieldsFunc(line, func(r rune) bool {
		return r == ',' || r == '\t' || r == ';' || unicode.IsSpace(r)
	})
	if len(fields) < 2 {
		return false
	}
	numbers := 0
	for _, field := range fields {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		if _, err := strconv.ParseFloat(strings.Trim(field, "%+-"), 64); err == nil {
			numbers++
		}
	}
	return len(fields) >= 2 && numbers*2 >= len(fields)
}

func isLargeStructuredJSON(text string) bool {
	trimmed := strings.TrimSpace(text)
	if len(trimmed) < 2 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return false
	}
	return json.Valid([]byte(trimmed))
}

func looksLikeTestBuildOutput(text, inputSummary string) bool {
	summary := strings.ToLower(inputSummary)
	commandHint := false
	for _, hint := range testBuildHints {
		if strings.Contains(summary, hint) {
			commandHint = true
			break
		}
	}
	markers := 0
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		// Documentation can quote real result lines without being test output.
		if strings.HasPrefix(line, "# ") || strings.HasPrefix(line, "## ") ||
			strings.HasPrefix(line, "### ") || strings.HasPrefix(line, "#### ") ||
			strings.HasPrefix(line, "##### ") || strings.HasPrefix(line, "###### ") ||
			strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			return false
		}
		switch {
		case line == "PASS", line == "FAIL", line == "BUILD SUCCESS", line == "BUILD SUCCESSFUL", line == "BUILD FAILED", line == "BUILD FAILURE":
			markers++
		case strings.HasPrefix(line, "--- PASS: "), strings.HasPrefix(line, "--- FAIL: "), strings.HasPrefix(line, "--- SKIP: "),
			strings.HasPrefix(line, "Tests: "), strings.HasPrefix(line, "Test Suites: "), strings.HasPrefix(line, "Test Files "),
			strings.HasPrefix(line, "exit status "):
			markers++
		case strings.HasPrefix(line, "ok\t") || strings.HasPrefix(line, "ok  "):
			fields := strings.Fields(line)
			if len(fields) >= 3 && (fields[2] == "(cached)" || strings.HasSuffix(fields[2], "s")) {
				markers++
			}
		case strings.HasPrefix(line, "coverage: "):
			fields := strings.Fields(line)
			if len(fields) == 4 && strings.HasSuffix(fields[1], "%") && fields[2] == "of" && fields[3] == "statements" {
				if _, err := strconv.ParseFloat(strings.TrimSuffix(fields[1], "%"), 64); err == nil {
					markers++
				}
			}
		case strings.HasPrefix(line, "===") && strings.HasSuffix(line, "===") && strings.Contains(line, " passed"):
			markers++
		}
	}
	if commandHint && markers >= 1 {
		return true
	}
	return markers >= 3
}

var testBuildHints = []string{
	"go test", "go build", "go vet", "golangci-lint", "pytest", "unittest",
	"npm test", "npm run build", "yarn test", "pnpm test", "jest", "vitest",
	"make ", "cargo test", "cargo build", "mvn ", "gradle", "tsc", "eslint",
	"ruff", "gcc", "clang", "cmake", "dotnet build", "dotnet test", "bazel",
	"rustc", "test", "build", "compile", "unit test",
}

func looksLikeListingTool(toolName, inputSummary string) bool {
	name := strings.ToLower(strings.TrimSpace(toolName))
	for _, hint := range []string{"grep", "glob", "ls", "list", "find", "tree", "search", "rg"} {
		if strings.Contains(name, hint) {
			return true
		}
	}
	summary := strings.ToLower(inputSummary)
	for _, hint := range []string{"grep", "rg ", "find ", "ls ", "tree", "glob", "listdir", "list_dir"} {
		if strings.Contains(summary, hint) {
			return true
		}
	}
	return false
}

func listingRepeated(text string, unique int) bool {
	lines := nonEmptyNormalizedLines(text)
	if len(lines) == 0 {
		return false
	}
	return unique*100 <= len(lines)*60
}
