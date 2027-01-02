// Package rule lists the diagnostics. Suppressions, rule levels, repairs and the
// documentation use this one list.
package rule

type Rule struct {
	Code string `json:"code"`
	// Level is the usual severity: some findings of a rule are more or less
	// certain. A rule that is off needs an entry in .tfck.hcl.
	Level   string `json:"level"`
	Summary string `json:"summary"`
	Fix     string `json:"fix,omitempty"` // What --fix does for some findings: safe, or unsafe with --unsafe.
}

var All = []Rule{
	{"TFCK-V001", "error", "The schema of the provider has no such argument or block.", "safe"},
	{"TFCK-V002", "error", "An argument or block that the provider requires is missing.", ""},
	{"TFCK-V003", "error", "A computed attribute cannot be set.", ""},
	{"TFCK-V004", "warning", "The provider marks this argument or type as deprecated.", ""},
	{"TFCK-V005", "error", "Too few or too many blocks of a kind.", ""},
	{"TFCK-V006", "error", "A value cannot be converted to the type of the argument.", ""},
	{"TFCK-V007", "error", "A value or a combination of arguments violates a limit that the provider states.", ""},
	{"TFCK-V008", "deferred", "A limit of the provider depends on an unknown value.", ""},
	{"TFCK-V009", "deferred", "The live provider did not finish its validation.", ""},
	{"TFCK-V010", "error", "The live provider rejected the configuration.", ""},
	{"TFCK-V011", "deferred", "The constraint catalog does not apply to the locked provider version.", ""},
	{"TFCK-V012", "error", "A value lies outside the range or list in the description of the argument.", ""},
	{"TFCK-V013", "error", "The provider has no such resource type, data source or action, or there is no such provider.", ""},
	{"TFCK_APPLY_KEYS", "warning", "count or for_each depends on a value that a first apply does not know yet.", ""},
	{"TFCK_ARGUMENT", "error", "A language block or a module call has no such argument.", "safe"},
	{"TFCK_BACKEND", "error", "The backend does not exist, two roots share a state, or a remote state output is missing.", ""},
	{"TFCK_BLOCK", "error", "A block type does not exist here, or an argument is written as a block.", "safe"},
	{"TFCK_CAN", "warning", "The result of can is always the same.", ""},
	{"TFCK_CHECK_DATA", "error", "A data source in a check block uses an unsupported argument.", ""},
	{"TFCK_COALESCE", "warning", "An argument of coalesce always wins or can never win.", ""},
	{"TFCK_COALESCELIST", "warning", "An argument of coalescelist always wins or can never win.", ""},
	{"TFCK_COERCE", "info", "An implicit conversion. A number that loses digits as a string is a warning.", "unsafe"},
	{"TFCK_COMPARE", "warning", "A comparison always has the same result, because the types differ or a value is not permitted.", "unsafe"},
	{"TFCK_CONDITION", "error", "A validation, precondition, postcondition or assertion fails or is not a boolean.", ""},
	{"TFCK_CONNECTION", "error", "A connection block is invalid.", ""},
	{"TFCK_CONVERSION", "warning", "A conversion such as tostring does nothing.", "unsafe"},
	{"TFCK_COUNT", "error", "count is invalid, or is unknown until apply.", ""},
	{"TFCK_CYCLE", "error", "Declarations or modules depend on themselves.", ""},
	{"TFCK_DEFAULT_INVALID", "warning", "The default of an input fails the validation of this input.", ""},
	{"TFCK_DEFAULT_NON_NULL", "info", "An input that cannot be null has a default, so no caller has to supply a value.", ""},
	{"TFCK_DUPLICATE", "error", "Two declarations have the same address.", ""},
	{"TFCK_DUPLICATE_KEY", "warning", "An object sets the same key twice. The last entry wins.", "unsafe"},
	{"TFCK_DYNAMIC", "error", "A dynamic block is invalid, or its content needs attributes of elements with an unknown type.", ""},
	{"TFCK_EACH", "error", "for_each is no map, object or set of strings.", ""},
	{"TFCK_ENUM", "warning", "A validation permits a string that the provider rejects.", ""},
	{"TFCK_EPHEMERAL", "error", "An ephemeral value reaches a place that stores it.", ""},
	{"TFCK_EVAL", "deferred", "An expression could not be evaluated.", ""},
	{"TFCK_EXPRESSION", "error", "An expression fails: an unsupported attribute, a wrong call or mismatched types.", "safe"},
	{"TFCK_EXTRA", "warning", "An object has an attribute that the declared type drops.", "safe"},
	{"TFCK_FUNCTION", "error", "A call of a provider function is invalid.", ""},
	{"TFCK_HIDDEN_ATTRIBUTE", "warning", "try, can or lookup hides an attribute that cannot exist.", "safe"},
	{"TFCK_IGNORE", "warning", "A tfck:ignore comment is invalid or unused.", ""},
	{"TFCK_IMPORT", "error", "An import block is invalid or has no matching resource.", ""},
	{"TFCK_INPUT", "error", "A value is given for an input that is not declared.", ""},
	{"TFCK_INPUT_UNAVAILABLE", "deferred", "A variable file or an input cannot be read.", ""},
	{"TFCK_INTERFACE", "warning", "A change since the base revision breaks callers of the module.", ""},
	{"TFCK_KEY", "error", "An instance key is null, sensitive or ephemeral.", ""},
	{"TFCK_KEYS", "deferred", "The instance keys depend on unknown inputs.", ""},
	{"TFCK_KEY_COVERAGE", "warning", "A map lacks an entry for a value that a validation permits.", ""},
	{"TFCK_LEGACY", "off", "Syntax that Terraform keeps for old configurations.", ""},
	{"TFCK_LIFECYCLE_PATH", "error", "ignore_changes or replace_triggered_by names something that does not exist.", ""},
	{"TFCK_LIMIT", "deferred", "An expansion or the number of cases is larger than the analysis budget.", ""},
	{"TFCK_LOCK", "warning", "The lockfile covers a single platform.", ""},
	{"TFCK_LOOKUP", "warning", "The default of lookup is never used.", "unsafe"},
	{"TFCK_META", "error", "A reference or value is not permitted in this argument of the language.", ""},
	{"TFCK_MODULE", "deferred", "A module could not be read. A directory that does not exist is an error.", ""},
	{"TFCK_MOVED", "error", "A moved block is invalid or conflicts with another one or with a declaration.", ""},
	{"TFCK_NAME", "error", "A name is no valid identifier.", ""},
	{"TFCK_NULL", "error", "A null is given where the contract excludes null.", ""},
	{"TFCK_NULL_BRANCH", "warning", "A test for null can never select this branch.", "unsafe"},
	{"TFCK_NULL_CONFLICT", "error", "An input must be null and must not be null at once.", ""},
	{"TFCK_NULL_DEFAULT", "info", "An explicit null selects the default of an input that cannot be null.", ""},
	{"TFCK_NULL_META", "warning", "count or for_each may be null.", ""},
	{"TFCK_NULL_USE", "warning", "A value that can be null reaches an operation that fails on null.", ""},
	{"TFCK_NULL_VALIDATION", "warning", "A validation excludes null, which the input contract does already.", ""},
	{"TFCK_OPTIONAL_DEFAULT", "warning", "An explicit null selects the default of an optional attribute.", ""},
	{"TFCK_OPTIONAL_USE", "warning", "An optional attribute without a default is used where null fails.", ""},
	{"TFCK_OVERRIDE_DEFAULT", "info", "An explicit null overrides the default of an input.", ""},
	{"TFCK_PROVIDER", "error", "A provider configuration or alias is missing or invalid.", ""},
	{"TFCK_PROVIDER_DEFAULT", "warning", "A provider upgrade changes the default of an argument that is not set.", ""},
	{"TFCK_PROVISIONER", "error", "A provisioner is invalid.", ""},
	{"TFCK_RANGE", "warning", "A validation permits a number that the provider rejects.", ""},
	{"TFCK_REFERENCE", "error", "A reference to something that is not declared.", "safe"},
	{"TFCK_REMOVED", "error", "A removed block is invalid, or its object is still declared.", ""},
	{"TFCK_REPLACE", "warning", "A change since the base revision destroys an object and creates it again.", ""},
	{"TFCK_REQUIRED", "error", "A required input or argument of a language block is missing.", ""},
	{"TFCK_SCHEMA", "deferred", "No schema of the provider is available.", ""},
	{"TFCK_SCOPE", "deferred", "A check needs something that static analysis does not have.", ""},
	{"TFCK_SENSITIVE", "error", "A sensitive value reaches a place that prints or compares it.", ""},
	{"TFCK_SPELLING", "warning", "An attribute of a value with the type any is probably misspelled.", ""},
	{"TFCK_TEST", "error", "A test file is invalid, or an assertion fails for its values.", ""},
	{"TFCK_TRY", "warning", "A later argument of try can never be selected.", "unsafe"},
	{"TFCK_TYPE", "error", "A value does not match a declared type, or the type is invalid.", ""},
	{"TFCK_UNMOVED", "warning", "An address changed since the base revision without a moved block.", ""},
	{"TFCK_UNPINNED", "off", "A module or provider has no version.", ""},
	{"TFCK_UNTYPED", "warning", "An input has no type.", ""},
	{"TFCK_UNUSED", "info", "Nothing uses this declaration, argument or output.", ""},
	{"TFCK_VALUE", "warning", "A value that is written down, or any value of another argument, can reach an argument that does not accept it.", ""},
	{"TFCK_VERSION", "error", "No version satisfies all constraints, or the lockfile selects one that they exclude.", ""},
}

var byCode = func() map[string]Rule {
	out := make(map[string]Rule, len(All))
	for _, r := range All {
		out[r.Code] = r
	}
	return out
}()

func Lookup(code string) (Rule, bool) {
	r, ok := byCode[code]
	return r, ok
}
