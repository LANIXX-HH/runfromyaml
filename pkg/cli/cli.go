package cli

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/fatih/color"
	"gopkg.in/yaml.v2"

	functions "github.com/lanixx/runfromyaml/pkg/functions"
)

// CommandType represents the type of command to execute
type CommandType string

const (
	CommandTypeExec          CommandType = "exec"
	CommandTypeShell         CommandType = "shell"
	CommandTypeDocker        CommandType = "docker"
	CommandTypeDockerCompose CommandType = "docker-compose"
	CommandTypeSSH           CommandType = "ssh"
	CommandTypeConfig        CommandType = "conf"
)

// OutputType represents where command output should be directed
type OutputType string

const (
	OutputTypeRest   OutputType = "rest"
	OutputTypeFile   OutputType = "file"
	OutputTypeStdout OutputType = "stdout"
)

// LogLevel represents the logging level
type LogLevel string

const (
	LogLevelInfo  LogLevel = "info"
	LogLevelError LogLevel = "error"
	LogLevelDebug LogLevel = "debug"
)

// Environment manages environment variables
type Environment struct {
	variables map[string]string
	shell     []string
}

// NewEnvironment creates a new environment manager
func NewEnvironment() *Environment {
	return &Environment{
		variables: make(map[string]string),
		shell:     make([]string, 0),
	}
}

// Set sets an environment variable
func (e *Environment) Set(key, value string) {
	e.variables[key] = value
	e.shell = append(e.shell, key+"="+value)
	_ = os.Setenv(key, value)
}

// Get retrieves an environment variable
func (e *Environment) Get(key string) string {
	return e.variables[key]
}

// GetVariables returns the entire variables map
func (e *Environment) GetVariables() map[string]string {
	return e.variables
}

// Shell returns the environment variables in shell format
func (e *Environment) Shell() []string {
	return e.shell
}

// Command represents a command to be executed
type Command struct {
	Type        CommandType
	Description string
	Values      []string
	Options     map[string]interface{}
	Env         *Environment
}

// CommandConfig holds common configuration for command execution
type CommandConfig struct {
	Env         *Environment
	Level       LogLevel
	Output      OutputType
	Description string
	Debug       bool
	WaitGroup   *sync.WaitGroup
}

// CommandExecutor handles command execution
type CommandExecutor struct {
	config CommandConfig
}

// NewCommandExecutor creates a new command executor
func NewCommandExecutor(config CommandConfig) *CommandExecutor {
	return &CommandExecutor{config: config}
}

// Execute runs the command based on its type
func (e *CommandExecutor) Execute(cmd *Command) error {
	e.expandEnv(cmd)
	switch cmd.Type {
	case CommandTypeExec:
		return e.executeExecCommand(cmd)
	case CommandTypeShell:
		return e.executeShellCommand(cmd)
	case CommandTypeDocker:
		return e.executeDockerCommand(cmd)
	case CommandTypeDockerCompose:
		return e.executeDockerComposeCommand(cmd)
	case CommandTypeSSH:
		return e.executeSSHCommand(cmd)
	case CommandTypeConfig:
		return e.handleConfigCommand(cmd)
	default:
		return fmt.Errorf("unknown command type: %s", cmd.Type)
	}
}

func (e *CommandExecutor) expandEnv(cmd *Command) {
	if expand, ok := cmd.Options["expandenv"].(bool); !ok || !expand {
		return
	}

	for i, value := range cmd.Values {
		cmd.Values[i] = os.ExpandEnv(value)
	}

	for key, value := range cmd.Options {
		// confdata is expanded via GoTemplate in handleConfigCommand instead
		if key == "confdata" {
			continue
		}
		cmd.Options[key] = e.expandValue(value)
	}

	if e.config.Debug {
		functions.PrintSwitch(color.FgHiBlack, "debug", string(e.config.Output), "# environment variables are expanded")
	}
}

func (e *CommandExecutor) expandValue(value interface{}) interface{} {
	switch v := value.(type) {
	case string:
		return os.ExpandEnv(v)
	case []interface{}:
		newSlice := make([]interface{}, len(v))
		for i, item := range v {
			newSlice[i] = e.expandValue(item)
		}
		return newSlice
	case map[interface{}]interface{}:
		newMap := make(map[interface{}]interface{})
		for key, val := range v {
			newMap[key] = e.expandValue(val)
		}
		return newMap
	default:
		return v
	}
}

func (e *CommandExecutor) executeCommand(cmd *Command, initialArgs []string) error {
	if len(cmd.Values) == 0 {
		return nil
	}
	cmds := splitCommands(cmd.Values)
	for _, cmdStr := range cmds {
		cmdStr = strings.TrimSpace(cmdStr)
		if cmdStr == "" {
			continue
		}
		cmdArgs := strings.Fields(cmdStr)
		if len(cmdArgs) == 0 {
			continue
		}
		fullArgs := append(initialArgs, cmdArgs...)
		if err := e.runCommand(fullArgs); err != nil {
			return err
		}
	}
	return nil
}

func (e *CommandExecutor) executeExecCommand(cmd *Command) error {
	// Handle empty values gracefully
	if len(cmd.Values) == 0 {
		functions.PrintSwitch(color.FgYellow, string(e.config.Level), string(e.config.Output), "# exec command with empty values - skipping execution")
		return nil
	}
	return e.executeCommand(cmd, nil)
}

func (e *CommandExecutor) executeShellCommand(cmd *Command) error {
	// Handle empty values gracefully
	if len(cmd.Values) == 0 {
		functions.PrintSwitch(color.FgYellow, string(e.config.Level), string(e.config.Output), "# shell command with empty values - skipping execution")
		return nil
	}

	// Filter out empty values
	nonEmptyValues := make([]string, 0, len(cmd.Values))
	for _, val := range cmd.Values {
		if strings.TrimSpace(val) != "" {
			nonEmptyValues = append(nonEmptyValues, val)
		}
	}

	if len(nonEmptyValues) == 0 {
		functions.PrintSwitch(color.FgYellow, string(e.config.Level), string(e.config.Output), "# shell command with only empty values - skipping execution")
		return nil
	}

	// Join shell commands - semicolons are already present in the values
	args := append([]string{"bash", "-c"}, strings.Join(nonEmptyValues, " "))
	return e.runCommand(args)
}

func (e *CommandExecutor) executeDockerCommand(cmd *Command) error {
	// If values are empty, we can't execute docker commands as they require commands to run
	if len(cmd.Values) == 0 {
		functions.PrintSwitch(color.FgYellow, string(e.config.Level), string(e.config.Output), "# docker command with empty values - skipping execution (docker commands require commands to execute)")
		return nil
	}
	args := e.buildDockerArgs(cmd)

	// docker run/exec wraps the command in `sh -c`, which requires the entire
	// command to be passed as a single argument - splitting it into separate
	// argv entries (like executeCommand does) makes sh silently drop everything
	// after the first word.
	cmds := splitCommands(cmd.Values)
	for _, cmdStr := range cmds {
		cmdStr = strings.TrimSpace(cmdStr)
		if cmdStr == "" {
			continue
		}
		fullArgs := append(append([]string{}, args...), cmdStr)
		if err := e.runCommand(fullArgs); err != nil {
			return err
		}
	}
	return nil
}

func (e *CommandExecutor) executeDockerComposeCommand(cmd *Command) error {
	args := e.buildDockerComposeArgs(cmd)

	// If values are empty, execute the docker-compose command without additional commands
	if len(cmd.Values) == 0 {
		functions.PrintSwitch(color.FgYellow, string(e.config.Level), string(e.config.Output), "# docker-compose command with empty values - executing base command only")
		return e.runCommand(args)
	}

	// If values are provided, execute additional commands inside containers
	cmds := splitCommands(cmd.Values)
	for _, cmdStr := range cmds {
		cmdStr = strings.TrimSpace(cmdStr)
		if cmdStr == "" {
			continue // Skip empty commands
		}
		cmdArgs := strings.Fields(cmdStr)
		if len(cmdArgs) == 0 {
			continue // Skip if no arguments after expansion
		}
		fullArgs := append(args, cmdArgs...)
		if err := e.runCommand(fullArgs); err != nil {
			return err
		}
	}
	return nil
}

func (e *CommandExecutor) executeSSHCommand(cmd *Command) error {
	// Handle empty values gracefully
	if len(cmd.Values) == 0 {
		functions.PrintSwitch(color.FgYellow, string(e.config.Level), string(e.config.Output), "# ssh command with empty values - skipping execution")
		return nil
	}
	args := e.buildSSHArgs(cmd)
	return e.executeCommand(cmd, args)
}

func (e *CommandExecutor) buildDockerArgs(cmd *Command) []string {
	command := cmd.Options["command"].(string)
	container := cmd.Options["container"].(string)
	if command == "run" {
		return []string{"docker", command, "-it", "--rm", container, "sh", "-c"}
	}
	return []string{"docker", command, container, "sh", "-c"}
}

func (e *CommandExecutor) buildDockerComposeArgs(cmd *Command) []string {
	args := []string{"docker-compose"}

	// Handle dcoptions
	if opts, exists := cmd.Options["dcoptions"]; exists {
		if optsSlice, ok := opts.([]interface{}); ok {
			for _, opt := range optsSlice {
				if strOpt, ok := opt.(string); ok {
					optArgs := strings.Fields(strOpt)
					args = append(args, optArgs...)
				}
			}
		}
	}

	// Add command
	if cmd, exists := cmd.Options["command"]; exists {
		if cmdStr, ok := cmd.(string); ok {
			args = append(args, cmdStr)
		}
	}

	// Handle cmdoptions
	if opts, exists := cmd.Options["cmdoptions"]; exists {
		if optsSlice, ok := opts.([]interface{}); ok {
			for _, opt := range optsSlice {
				if strOpt, ok := opt.(string); ok {
					optArgs := strings.Fields(strOpt)
					args = append(args, optArgs...)
				}
			}
		}
	}

	// Add service if it exists
	if service, exists := cmd.Options["service"]; exists {
		if serviceStr, ok := service.(string); ok && serviceStr != "" {
			args = append(args, serviceStr)
		}
	}

	return args
}

func (e *CommandExecutor) buildSSHArgs(cmd *Command) []string {
	user := cmd.Options["user"].(string)
	host := cmd.Options["host"].(string)
	port := cmd.Options["port"].(int)

	args := []string{"ssh", "-p", strconv.Itoa(port), "-l", user, host}

	// Handle SSH options
	if opts, exists := cmd.Options["options"]; exists {
		if optsSlice, ok := opts.([]interface{}); ok {
			for _, opt := range optsSlice {
				if strOpt, ok := opt.(string); ok {
					args = append(args, strOpt)
				}
			}
		}
	}

	return args
}

func (e *CommandExecutor) handleConfigCommand(cmd *Command) error {
	var confdata, confdest string
	var confperm os.FileMode

	if data := cmd.Options["confdata"]; data != nil {
		confdata = data.(string)
	}

	if dest := cmd.Options["confdest"]; dest != nil {
		confdest = dest.(string)
	}

	if perm := cmd.Options["confperm"]; perm != nil {
		confperm = os.FileMode(int(perm.(int)))
	}

	if expand, ok := cmd.Options["expandenv"].(bool); ok && expand && confdata != "" {
		confdata = functions.GoTemplate(e.config.Env.GetVariables(), confdata)
	}

	// Handle empty config gracefully
	if confdata == "" && confdest == "" {
		functions.PrintSwitch(color.FgYellow, string(e.config.Level), string(e.config.Output), "# config command with empty data and destination - skipping")
		return nil
	}

	if confdata != "" && confdest != "" && string(rune(confperm)) != "" {
		functions.WriteFile(confdata, confdest, confperm)
		functions.PrintSwitch(color.FgGreen, string(e.config.Level), string(e.config.Output), "# create ", confdest)
	} else if confdest != "" {
		functions.PrintSwitch(color.FgYellow, string(e.config.Level), string(e.config.Output), "# config command missing data or permissions for ", confdest)
	}

	return nil
}

func (e *CommandExecutor) runCommand(cmd []string) error {
	command := exec.Command(cmd[0], cmd[1:]...)
	command.Env = append(os.Environ(), e.config.Env.shell...)
	functions.PrintSwitch(color.FgYellow, string(e.config.Level), string(e.config.Output), strings.Trim(fmt.Sprint(cmd), "[]"), "\n")

	switch e.config.Output {
	case OutputTypeRest:
		out, err := command.CombinedOutput()
		if err != nil {
			functions.PrintRest(color.FgRed, "error", "Error: ", err, string(out))
			return err
		}
		functions.PrintRest(color.FgHiWhite, string(e.config.Level), string(out))
	case OutputTypeFile:
		out, err := command.CombinedOutput()
		if err != nil {
			functions.PrintFile("error", "Error: ", err, string(out))
			return err
		}
		functions.PrintFile(string(e.config.Level), string(out))
	case OutputTypeStdout:
		command.Stdout = os.Stdout
		command.Stdin = os.Stdin
		command.Stderr = os.Stderr
		if err := command.Run(); err != nil {
			functions.PrintColor(color.FgRed, "error", "Error: ", err)
			return err
		}
	}
	return nil
}

func splitCommands(cmd []string) []string {
	var result []string
	var current string
	inQuote := false
	inDoubleQuote := false
	for _, part := range cmd {
		for _, char := range part {
			switch char {
			case '"':
				if !inQuote {
					inDoubleQuote = !inDoubleQuote
				}
			case '\'':
				if !inDoubleQuote {
					inQuote = !inQuote
				}
			case ';':
				if !inQuote && !inDoubleQuote {
					result = append(result, current)
					current = ""
					continue
				}
			}
			current += string(char)
		}
		current += " "
	}
	result = append(result, strings.TrimSpace(current))
	return result
}

// YAMLConfig represents the structure of the YAML file
type YAMLConfig struct {
	Logging []map[string]string      `yaml:"logging"`
	Env     []map[string]string      `yaml:"env"`
	Cmd     []map[string]interface{} `yaml:"cmd"`
}

// Runfromyaml executes commands from YAML file
func Runfromyaml(yamlFile []byte, debug bool) error {
	var config YAMLConfig
	if err := yaml.Unmarshal(yamlFile, &config); err != nil {
		return fmt.Errorf("failed to parse YAML: %w", err)
	}

	env := NewEnvironment()
	if env == nil {
		return fmt.Errorf("failed to create environment instance")
	}

	if debug {
		functions.PrintSwitch(color.FgRed, "debug", "stdout", "env block: ", config.Env)
	}

	parseEnvironmentVariables(config, env)

	if debug {
		for _, envVar := range config.Env {
			functions.PrintSwitch(color.FgRed, "debug", "stdout", envVar["key"]+"="+envVar["value"])
		}
	}

	outputType, outputLevel := parseLoggingSettings(config)

	executor := NewCommandExecutor(CommandConfig{
		Env:       env,
		Level:     LogLevel(outputLevel),
		Output:    OutputType(outputType),
		Debug:     debug,
		WaitGroup: &sync.WaitGroup{},
	})

	// Process commands
	for i, cmdBlock := range config.Cmd {
		if debug {
			functions.PrintSwitch(color.FgHiBlue, "debug", outputType, fmt.Sprintf("\n# %d", i+1))
		}

		// Validate required fields
		cmdType, ok := cmdBlock["type"].(string)
		if !ok {
			return fmt.Errorf("command block %d: missing or invalid 'type' field", i+1)
		}

		// Convert map[string]interface{} to map[interface{}]interface{} for function calls
		genericCmdBlock := make(map[interface{}]interface{})
		for k, v := range cmdBlock {
			genericCmdBlock[k] = v
		}

		if debug {
			functions.PrintSwitch(color.FgHiBlue, "debug", outputType, "YAML Block: \n---\n", genericCmdBlock, "\n---\n")
		}

		cmd := &Command{
			Type:        CommandType(cmdType),
			Description: functions.EvaluateDescription(genericCmdBlock),
			Values:      functions.ExtractAndExpand(genericCmdBlock, "values"),
			Options:     make(map[string]interface{}),
			Env:         env,
		}

		// Copy all options from the YAML block
		for k, v := range cmdBlock {
			if k != "type" && k != "values" {
				cmd.Options[k] = v
			}
		}

		// Validate command before execution
		if err := validateCommand(cmd); err != nil {
			return fmt.Errorf("command block %d validation failed: %w", i+1, err)
		}

		if cmd.Description != "" {
			functions.PrintSwitch(color.FgGreen, outputLevel, outputType, "\n"+cmd.Description)
		}

		if err := executor.Execute(cmd); err != nil {
			return fmt.Errorf("failed to execute command block %d (%s): %w", i+1, cmdType, err)
		}
	}

	return nil
}

// validateCommand validates a command before execution
func validateCommand(cmd *Command) error {
	// Validate command type
	validTypes := []CommandType{
		CommandTypeExec,
		CommandTypeShell,
		CommandTypeDocker,
		CommandTypeDockerCompose,
		CommandTypeSSH,
		CommandTypeConfig,
	}

	isValidType := false
	for _, validType := range validTypes {
		if cmd.Type == validType {
			isValidType = true
			break
		}
	}

	if !isValidType {
		return fmt.Errorf("invalid command type: %s", cmd.Type)
	}

	// Validate type-specific requirements only if values are provided
	// This allows empty command blocks for documentation or placeholder purposes
	switch cmd.Type {
	case CommandTypeDocker:
		// Only validate required fields if values are provided
		if len(cmd.Values) > 0 {
			if container, ok := cmd.Options["container"].(string); !ok || container == "" {
				return fmt.Errorf("docker command with values requires 'container' field")
			}
			if command, ok := cmd.Options["command"].(string); !ok || command == "" {
				return fmt.Errorf("docker command with values requires 'command' field")
			}
		}

	case CommandTypeSSH:
		// Only validate required fields if values are provided
		if len(cmd.Values) > 0 {
			if user, ok := cmd.Options["user"].(string); !ok || user == "" {
				return fmt.Errorf("ssh command with values requires 'user' field")
			}
			if host, ok := cmd.Options["host"].(string); !ok || host == "" {
				return fmt.Errorf("ssh command with values requires 'host' field")
			}
		}

	case CommandTypeConfig:
		// Config commands still require destination and data if they exist
		if dest, ok := cmd.Options["confdest"].(string); ok && dest != "" {
			if data, ok := cmd.Options["confdata"].(string); !ok || data == "" {
				return fmt.Errorf("config command with 'confdest' requires 'confdata' field")
			}
		}
		if data, ok := cmd.Options["confdata"].(string); ok && data != "" {
			if dest, ok := cmd.Options["confdest"].(string); !ok || dest == "" {
				return fmt.Errorf("config command with 'confdata' requires 'confdest' field")
			}
		}
	}

	// Allow empty values blocks - useful for documentation, placeholders, or conditional execution
	// No validation required for empty values

	return nil
}

// InteractiveShell provides an interactive shell for command input
func InteractiveShell(shell string) ([]string, error) {
	var commands []string
	reader := bufio.NewReader(os.Stdin)

	fmt.Printf("🐚 Interactive Shell Mode (%s)\n", shell)
	fmt.Println("Commands will be executed AND recorded for YAML generation")
	fmt.Println("Enter commands (type 'exit' to finish):")
	fmt.Println()

	for {
		fmt.Print("> ")
		input, err := reader.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("error reading input: %w", err)
		}

		input = strings.TrimSpace(input)
		if input == "exit" {
			break
		}

		if input != "" {
			// Record the command for YAML generation
			commands = append(commands, input)

			// Execute the command and show output
			fmt.Printf("🔄 Executing: %s\n", input)
			if err := executeAndShowCommand(input, shell); err != nil {
				fmt.Printf("❌ Error: %v\n", err)
			}
			fmt.Println() // Add spacing between commands
		}
	}

	return commands, nil
}

// executeAndShowCommand executes a command and shows its output
func executeAndShowCommand(command, shell string) error {
	var cmd *exec.Cmd

	switch shell {
	case "bash":
		cmd = exec.Command("bash", "-c", command)
	case "sh":
		cmd = exec.Command("sh", "-c", command)
	case "zsh":
		cmd = exec.Command("zsh", "-c", command)
	case "fish":
		cmd = exec.Command("fish", "-c", command)
	case "powershell":
		cmd = exec.Command("powershell", "-Command", command)
	case "cmd":
		cmd = exec.Command("cmd", "/C", command)
	default:
		// Default to bash on Unix-like systems, cmd on Windows
		if runtime.GOOS == "windows" {
			cmd = exec.Command("cmd", "/C", command)
		} else {
			cmd = exec.Command("bash", "-c", command)
		}
	}

	// Set up pipes to capture and display output
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin

	return cmd.Run()
}

func parseEnvironmentVariables(config YAMLConfig, env *Environment) {
	// Parse OS environment variables
	for _, envVar := range os.Environ() {
		parts := strings.SplitN(envVar, "=", 2)
		env.Set(parts[0], parts[1])
	}

	// Parse YAML environment variables
	for _, envVar := range config.Env {
		if key, ok := envVar["key"]; ok {
			if value, ok := envVar["value"]; ok {
				env.Set(key, value)
			}
		}
	}
}

func parseLoggingSettings(config YAMLConfig) (string, string) {
	var outputType, outputLevel string

	for _, logEntry := range config.Logging {
		if output, exists := logEntry["output"]; exists {
			outputType = output
		}
		if level, exists := logEntry["level"]; exists {
			outputLevel = level
		}
	}

	return outputType, outputLevel
}
