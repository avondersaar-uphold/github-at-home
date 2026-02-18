package workflow

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Context holds the data available in ${{ }} expressions.
type Context struct {
	GitHub  GitHubContext
	Env     map[string]string
	Secrets map[string]string
	Vars    map[string]string
	Matrix  map[string]any
	Steps   map[string]StepResult
	Job     JobContext
	Runner  RunnerContext
	Inputs  map[string]string
}

// GitHubContext holds github.* context values.
type GitHubContext struct {
	SHA            string `json:"sha"`
	Ref            string `json:"ref"`
	RefName        string `json:"ref_name"`
	RefType        string `json:"ref_type"` // branch or tag
	EventName      string `json:"event_name"`
	Workflow       string `json:"workflow"`
	Repository     string `json:"repository"`
	RepositoryOwner string `json:"repository_owner"`
	Actor          string `json:"actor"`
	RunID          string `json:"run_id"`
	RunNumber      string `json:"run_number"`
	ServerURL      string `json:"server_url"`
	APIURL         string `json:"api_url"`
	Workspace      string `json:"workspace"`
	Action         string `json:"action"`
	Token          string `json:"token"`
	HeadRef        string `json:"head_ref"`
	BaseRef        string `json:"base_ref"`
	Event          map[string]any `json:"event"`
}

// StepResult holds the result of a completed step.
type StepResult struct {
	Outcome    string            // success, failure, cancelled, skipped
	Conclusion string            // same as outcome unless continue-on-error
	Outputs    map[string]string
}

// JobContext holds job-level context.
type JobContext struct {
	Status string // success, failure, cancelled
}

// RunnerContext holds runner-level context.
type RunnerContext struct {
	OS        string
	Arch      string
	Name      string
	Temp      string
	ToolCache string
}

var exprPattern = regexp.MustCompile(`\$\{\{\s*(.*?)\s*\}\}`)

// Evaluate replaces ${{ expr }} in a string with evaluated values.
func (c *Context) Evaluate(input string) (string, error) {
	var evalErr error
	result := exprPattern.ReplaceAllStringFunc(input, func(match string) string {
		if evalErr != nil {
			return match
		}
		sub := exprPattern.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		expr := strings.TrimSpace(sub[1])
		val, err := c.evalExpression(expr)
		if err != nil {
			evalErr = err
			return match
		}
		return fmt.Sprintf("%v", val)
	})
	return result, evalErr
}

// EvaluateCondition evaluates an if: condition expression.
// Returns true if the step/job should run.
func (c *Context) EvaluateCondition(expr string) (bool, error) {
	if expr == "" {
		return true, nil
	}
	// GitHub Actions implicitly wraps if: conditions in ${{ }}
	// if they don't already have it
	expr = strings.TrimSpace(expr)
	if strings.HasPrefix(expr, "${{") && strings.HasSuffix(expr, "}}") {
		expr = strings.TrimPrefix(expr, "${{")
		expr = strings.TrimSuffix(expr, "}}")
		expr = strings.TrimSpace(expr)
	}

	val, err := c.evalExpression(expr)
	if err != nil {
		return false, err
	}

	return isTruthy(val), nil
}

// evalExpression evaluates a single expression string.
func (c *Context) evalExpression(expr string) (any, error) {
	expr = strings.TrimSpace(expr)

	// Status functions
	switch expr {
	case "success()":
		return c.Job.Status == "" || c.Job.Status == "success", nil
	case "failure()":
		return c.Job.Status == "failure", nil
	case "always()":
		return true, nil
	case "cancelled()":
		return c.Job.Status == "cancelled", nil
	}

	// Logical NOT
	if strings.HasPrefix(expr, "!") {
		inner, err := c.evalExpression(expr[1:])
		if err != nil {
			return nil, err
		}
		return !isTruthy(inner), nil
	}

	// Logical operators (simple left-to-right, no precedence beyond this)
	if idx := findOperator(expr, "&&"); idx >= 0 {
		left, err := c.evalExpression(expr[:idx])
		if err != nil {
			return nil, err
		}
		right, err := c.evalExpression(expr[idx+2:])
		if err != nil {
			return nil, err
		}
		return isTruthy(left) && isTruthy(right), nil
	}
	if idx := findOperator(expr, "||"); idx >= 0 {
		left, err := c.evalExpression(expr[:idx])
		if err != nil {
			return nil, err
		}
		right, err := c.evalExpression(expr[idx+2:])
		if err != nil {
			return nil, err
		}
		return isTruthy(left) || isTruthy(right), nil
	}

	// Comparison operators
	for _, op := range []string{"!=", "==", "<=", ">=", "<", ">"} {
		if idx := findOperator(expr, op); idx >= 0 {
			left, err := c.evalExpression(expr[:idx])
			if err != nil {
				return nil, err
			}
			right, err := c.evalExpression(expr[idx+len(op):])
			if err != nil {
				return nil, err
			}
			return compare(left, right, op)
		}
	}

	// Parenthesized expression
	if strings.HasPrefix(expr, "(") && strings.HasSuffix(expr, ")") {
		return c.evalExpression(expr[1 : len(expr)-1])
	}

	// Function calls
	if idx := strings.Index(expr, "("); idx > 0 && strings.HasSuffix(expr, ")") {
		fname := strings.TrimSpace(expr[:idx])
		argsStr := expr[idx+1 : len(expr)-1]
		return c.evalFunction(fname, argsStr)
	}

	// String literals
	if (strings.HasPrefix(expr, "'") && strings.HasSuffix(expr, "'")) ||
		(strings.HasPrefix(expr, "\"") && strings.HasSuffix(expr, "\"")) {
		return expr[1 : len(expr)-1], nil
	}

	// Boolean and null literals
	switch strings.ToLower(expr) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "null":
		return nil, nil
	}

	// Numeric literals
	if n, err := strconv.ParseFloat(expr, 64); err == nil {
		return n, nil
	}

	// Context property access: github.sha, secrets.MY_SECRET, etc.
	return c.resolveProperty(expr)
}

// resolveProperty resolves a dotted property path like "github.sha".
func (c *Context) resolveProperty(path string) (any, error) {
	parts := strings.SplitN(path, ".", 2)
	root := parts[0]
	rest := ""
	if len(parts) > 1 {
		rest = parts[1]
	}

	switch root {
	case "github":
		return resolveFromJSON(c.GitHub, rest)
	case "env":
		if rest == "" {
			return c.Env, nil
		}
		return c.Env[rest], nil
	case "secrets":
		if rest == "" {
			return c.Secrets, nil
		}
		return c.Secrets[rest], nil
	case "vars":
		if rest == "" {
			return c.Vars, nil
		}
		return c.Vars[rest], nil
	case "matrix":
		if rest == "" {
			return c.Matrix, nil
		}
		return c.Matrix[rest], nil
	case "steps":
		return c.resolveSteps(rest)
	case "job":
		if rest == "status" {
			return c.Job.Status, nil
		}
		return nil, nil
	case "runner":
		return resolveFromJSON(c.Runner, rest)
	case "inputs":
		if rest == "" {
			return c.Inputs, nil
		}
		return c.Inputs[rest], nil
	}

	return nil, fmt.Errorf("unknown context %q", root)
}

// resolveSteps handles steps.<id>.outputs.<name> and steps.<id>.outcome etc.
func (c *Context) resolveSteps(path string) (any, error) {
	parts := strings.SplitN(path, ".", 2)
	stepID := parts[0]
	step, ok := c.Steps[stepID]
	if !ok {
		return "", nil
	}
	if len(parts) == 1 {
		return step, nil
	}
	rest := parts[1]
	switch {
	case rest == "outcome":
		return step.Outcome, nil
	case rest == "conclusion":
		return step.Conclusion, nil
	case strings.HasPrefix(rest, "outputs."):
		key := strings.TrimPrefix(rest, "outputs.")
		return step.Outputs[key], nil
	case rest == "outputs":
		return step.Outputs, nil
	}
	return "", nil
}

// resolveFromJSON marshals a struct to a map and resolves a path on it.
func resolveFromJSON(v any, path string) (any, error) {
	if path == "" {
		return v, nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}

	parts := strings.Split(path, ".")
	var current any = m
	for _, p := range parts {
		switch cur := current.(type) {
		case map[string]any:
			current = cur[p]
		default:
			return nil, nil
		}
	}
	return current, nil
}

// evalFunction evaluates built-in functions.
func (c *Context) evalFunction(name, argsStr string) (any, error) {
	args, err := c.parseArgs(argsStr)
	if err != nil {
		return nil, err
	}

	switch name {
	case "contains":
		if len(args) != 2 {
			return nil, fmt.Errorf("contains() requires 2 arguments")
		}
		return containsFunc(args[0], args[1]), nil
	case "startsWith":
		if len(args) != 2 {
			return nil, fmt.Errorf("startsWith() requires 2 arguments")
		}
		return strings.HasPrefix(toString(args[0]), toString(args[1])), nil
	case "endsWith":
		if len(args) != 2 {
			return nil, fmt.Errorf("endsWith() requires 2 arguments")
		}
		return strings.HasSuffix(toString(args[0]), toString(args[1])), nil
	case "format":
		if len(args) < 1 {
			return nil, fmt.Errorf("format() requires at least 1 argument")
		}
		return formatFunc(args), nil
	case "join":
		if len(args) < 1 || len(args) > 2 {
			return nil, fmt.Errorf("join() requires 1 or 2 arguments")
		}
		sep := ","
		if len(args) == 2 {
			sep = toString(args[1])
		}
		return joinFunc(args[0], sep), nil
	case "toJSON", "toJson":
		if len(args) != 1 {
			return nil, fmt.Errorf("toJSON() requires 1 argument")
		}
		data, err := json.Marshal(args[0])
		if err != nil {
			return nil, err
		}
		return string(data), nil
	case "fromJSON", "fromJson":
		if len(args) != 1 {
			return nil, fmt.Errorf("fromJSON() requires 1 argument")
		}
		var result any
		if err := json.Unmarshal([]byte(toString(args[0])), &result); err != nil {
			return nil, err
		}
		return result, nil
	case "hashFiles":
		// Stub — would need filesystem access
		return "", nil
	case "success":
		return c.Job.Status == "" || c.Job.Status == "success", nil
	case "failure":
		return c.Job.Status == "failure", nil
	case "always":
		return true, nil
	case "cancelled":
		return c.Job.Status == "cancelled", nil
	}

	return nil, fmt.Errorf("unknown function %q", name)
}

// parseArgs splits a comma-separated argument string, evaluating each arg.
func (c *Context) parseArgs(argsStr string) ([]any, error) {
	argsStr = strings.TrimSpace(argsStr)
	if argsStr == "" {
		return nil, nil
	}

	// Simple comma splitting (doesn't handle nested commas in strings perfectly,
	// but works for common cases)
	var args []any
	depth := 0
	start := 0
	inString := false
	stringChar := byte(0)

	for i := 0; i < len(argsStr); i++ {
		ch := argsStr[i]
		if inString {
			if ch == stringChar {
				inString = false
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			inString = true
			stringChar = ch
			continue
		}
		if ch == '(' {
			depth++
		} else if ch == ')' {
			depth--
		} else if ch == ',' && depth == 0 {
			val, err := c.evalExpression(strings.TrimSpace(argsStr[start:i]))
			if err != nil {
				return nil, err
			}
			args = append(args, val)
			start = i + 1
		}
	}

	val, err := c.evalExpression(strings.TrimSpace(argsStr[start:]))
	if err != nil {
		return nil, err
	}
	args = append(args, val)
	return args, nil
}

// findOperator finds the index of an operator in an expression,
// respecting parentheses and string literals.
func findOperator(expr string, op string) int {
	depth := 0
	inString := false
	stringChar := byte(0)

	for i := 0; i < len(expr)-len(op)+1; i++ {
		ch := expr[i]
		if inString {
			if ch == stringChar {
				inString = false
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			inString = true
			stringChar = ch
			continue
		}
		if ch == '(' {
			depth++
		} else if ch == ')' {
			depth--
		} else if depth == 0 && expr[i:i+len(op)] == op {
			// Make sure we're not matching a substring of a longer operator
			if op == "=" && i+2 < len(expr) && expr[i+1] == '=' {
				continue
			}
			if op == "!" && i+1 < len(expr) && expr[i+1] == '=' {
				continue
			}
			if op == "<" && i+1 < len(expr) && expr[i+1] == '=' {
				continue
			}
			if op == ">" && i+1 < len(expr) && expr[i+1] == '=' {
				continue
			}
			return i
		}
	}
	return -1
}

// compare performs comparison between two values.
func compare(left, right any, op string) (bool, error) {
	ls := toString(left)
	rs := toString(right)

	// Try numeric comparison first
	ln, lErr := strconv.ParseFloat(ls, 64)
	rn, rErr := strconv.ParseFloat(rs, 64)

	if lErr == nil && rErr == nil {
		switch op {
		case "==":
			return ln == rn, nil
		case "!=":
			return ln != rn, nil
		case "<":
			return ln < rn, nil
		case ">":
			return ln > rn, nil
		case "<=":
			return ln <= rn, nil
		case ">=":
			return ln >= rn, nil
		}
	}

	// Fall back to string comparison
	switch op {
	case "==":
		return strings.EqualFold(ls, rs), nil
	case "!=":
		return !strings.EqualFold(ls, rs), nil
	case "<":
		return ls < rs, nil
	case ">":
		return ls > rs, nil
	case "<=":
		return ls <= rs, nil
	case ">=":
		return ls >= rs, nil
	}

	return false, fmt.Errorf("unknown operator %q", op)
}

// isTruthy determines if a value is truthy in GitHub Actions expression context.
func isTruthy(v any) bool {
	if v == nil {
		return false
	}
	switch val := v.(type) {
	case bool:
		return val
	case string:
		return val != "" && val != "0" && strings.ToLower(val) != "false"
	case float64:
		return val != 0
	case int:
		return val != 0
	default:
		return true
	}
}

// toString converts a value to its string representation.
func toString(v any) string {
	if v == nil {
		return ""
	}
	switch val := v.(type) {
	case string:
		return val
	case bool:
		if val {
			return "true"
		}
		return "false"
	case float64:
		if val == float64(int64(val)) {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'f', -1, 64)
	default:
		return fmt.Sprintf("%v", val)
	}
}

// containsFunc implements the contains() function.
func containsFunc(haystack, needle any) bool {
	// If haystack is a slice/array, check if needle is in it
	switch h := haystack.(type) {
	case []any:
		needleStr := strings.ToLower(toString(needle))
		for _, item := range h {
			if strings.ToLower(toString(item)) == needleStr {
				return true
			}
		}
		return false
	default:
		return strings.Contains(
			strings.ToLower(toString(haystack)),
			strings.ToLower(toString(needle)),
		)
	}
}

// formatFunc implements the format() function.
func formatFunc(args []any) string {
	if len(args) == 0 {
		return ""
	}
	tmpl := toString(args[0])
	for i := 1; i < len(args); i++ {
		placeholder := fmt.Sprintf("{%d}", i-1)
		tmpl = strings.ReplaceAll(tmpl, placeholder, toString(args[i]))
	}
	return tmpl
}

// joinFunc implements the join() function.
func joinFunc(v any, sep string) string {
	switch val := v.(type) {
	case []any:
		parts := make([]string, len(val))
		for i, item := range val {
			parts[i] = toString(item)
		}
		return strings.Join(parts, sep)
	case string:
		return val
	default:
		return toString(v)
	}
}
