package company

// RenderInput is one launch of a checked role: what Check read, the launch's
// own names, and the host values a recipe may name.
type RenderInput struct {
	Workspace, Team, Role, Session string
	// RecipeName is empty for a role that names no recipe.
	RecipeName   string
	Recipe       *Recipe
	Company      Ident
	Entry        Definition
	Definition   []byte
	Templates    map[string][]byte
	Params       map[string]string
	GlobalHolder bool
	Env          Env
}

// NamedMCPServer is one MCP server of a launch.
type NamedMCPServer struct {
	Name    string
	Command string
	Args    []string
}

// Launch is what a role starts with.
type Launch struct {
	// Prompt is the one system prompt.
	Prompt []byte
	// Command is empty for the adapter's own.
	Command string
	Args    []string
	Env     map[string]string
	Unset   []string
	MCP     []NamedMCPServer
	// StrictMCP is true when any server asks for it.
	StrictMCP bool
}

// Render turns a checked role into its launch.
func Render(in RenderInput) (*Launch, error) { return &Launch{}, nil }
