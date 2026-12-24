// Package testcompose owns the small Docker Compose process boundary shared by
// service-backed repository tests.
package testcompose

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/islishude/etherview/internal/polling"
)

type Executor interface {
	Run(context.Context, Command) ([]byte, error)
}

type Command struct {
	Name string
	Args []string
	Dir  string
	Env  []string
}

type OSExecutor struct {
	Stdout io.Writer
	Stderr io.Writer
}

func (e OSExecutor) Run(ctx context.Context, command Command) ([]byte, error) {
	cmd := exec.CommandContext(ctx, command.Name, command.Args...)
	cmd.Dir = command.Dir
	cmd.Env = command.Env
	var captured bytes.Buffer
	// os/exec copies distinct stdout/stderr writers concurrently. Serialize
	// both capture and streaming, including when the caller shares one sink.
	var outputMu sync.Mutex
	cmd.Stdout = lockedWriter{mu: &outputMu, writer: io.MultiWriter(&captured, writerOrDiscard(e.Stdout))}
	cmd.Stderr = lockedWriter{mu: &outputMu, writer: io.MultiWriter(&captured, writerOrDiscard(e.Stderr))}
	if err := cmd.Run(); err != nil {
		return captured.Bytes(), fmt.Errorf("%s %s: %w", command.Name, strings.Join(command.Args, " "), err)
	}
	return captured.Bytes(), nil
}

type lockedWriter struct {
	mu     *sync.Mutex
	writer io.Writer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writer.Write(p)
}

func writerOrDiscard(writer io.Writer) io.Writer {
	if writer == nil {
		return io.Discard
	}
	return writer
}

type Project struct {
	Root string
	// ProjectDirectory anchors Compose build contexts and bind mounts.
	// It defaults to Root; standalone fixtures may use their own directory.
	ProjectDirectory string
	Name             string
	Files            []string
	Profiles         []string
	Env              map[string]string
	Executor         Executor
}

func New(root, name string, files ...string) *Project {
	return &Project{
		Root:             root,
		ProjectDirectory: root,
		Name:             name,
		Files:            files,
		Executor:         OSExecutor{Stdout: os.Stdout, Stderr: os.Stderr},
	}
}

// NewQuiet returns a project that captures Compose output without streaming
// successful lifecycle progress to the caller's terminal. Project.Run still
// includes the captured output once when a command fails.
func NewQuiet(root, name string, files ...string) *Project {
	project := New(root, name, files...)
	project.Executor = OSExecutor{}
	return project
}

func UniqueProjectName(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, os.Getpid(), time.Now().UnixNano())
}

func (p *Project) Run(ctx context.Context, arguments ...string) ([]byte, error) {
	if p.Executor == nil {
		return nil, fmt.Errorf("compose project %q has no executor", p.Name)
	}
	docker := os.Getenv("DOCKER")
	if docker == "" {
		docker = "docker"
	}
	command := p.command(docker, "compose")
	command.Args = append(command.Args, arguments...)
	output, err := p.Executor.Run(ctx, command)
	if err != nil {
		return output, fmt.Errorf("compose project %q: %w\n%s", p.Name, err, strings.TrimSpace(string(output)))
	}
	return output, nil
}

func (p *Project) command(name string, args ...string) Command {
	if p.ProjectDirectory != "" {
		args = append(args, "--project-directory", p.ProjectDirectory)
	}
	if p.Name != "" {
		args = append(args, "-p", p.Name)
	}
	for _, file := range p.Files {
		if !filepath.IsAbs(file) {
			file = filepath.Join(p.Root, file)
		}
		args = append(args, "-f", file)
	}
	for _, profile := range p.Profiles {
		args = append(args, "--profile", profile)
	}

	env := append([]string(nil), os.Environ()...)
	for key, value := range p.Env {
		env = append(env, key+"="+value)
	}
	return Command{
		Name: name,
		Args: args,
		Dir:  p.Root,
		Env:  env,
	}
}

func (p *Project) Up(ctx context.Context, services ...string) error {
	args := []string{"up", "-d", "--wait", "--wait-timeout", "90", "--remove-orphans"}
	args = append(args, services...)
	_, err := p.Run(ctx, args...)
	return err
}

func (p *Project) Down(ctx context.Context) error {
	_, err := p.Run(ctx, "--all-resources", "down", "--volumes", "--remove-orphans")
	return err
}

func (p *Project) Logs(ctx context.Context) string {
	output, _ := p.Run(ctx, "logs", "--no-color", "--timestamps")
	return string(output)
}

func (p *Project) Port(ctx context.Context, service string, containerPort int) (string, error) {
	// Docker may report the requested ephemeral port (0) briefly after
	// the container is healthy. Never hand that placeholder to a client.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		output, err := p.Run(ctx, "port", service, strconv.Itoa(containerPort))
		if err != nil {
			return "", err
		}
		bindings := strings.Fields(string(output))
		if len(bindings) == 0 {
			return "", fmt.Errorf("compose project %q service %q has no published port %d", p.Name, service, containerPort)
		}
		for _, binding := range bindings {
			index := strings.LastIndexByte(binding, ':')
			port, err := strconv.ParseUint(binding[index+1:], 10, 16)
			if index < 0 || err != nil {
				return "", fmt.Errorf("invalid Compose port binding %q", binding)
			}
			if port != 0 {
				return "127.0.0.1:" + strconv.FormatUint(port, 10), nil
			}
		}
		if err := polling.Delay(ctx, 100*time.Millisecond); err != nil {
			return "", fmt.Errorf("compose project %q service %q waiting for port %d: %w", p.Name, service, containerPort, err)
		}
	}
}

// PreviewCompilerCache uses the same host validation and restricted lifecycle
// container as daily Preview. The caller owns stopping its project before clean.
func (p *Project) PreviewCompilerCache(ctx context.Context, action string) error {
	node := os.Getenv("NODE")
	if node == "" {
		node = "node"
	}
	command := p.command(node, filepath.Join(p.Root, "preview/scripts/compiler-cache.mjs"), action)
	output, err := p.Executor.Run(ctx, command)
	if err != nil {
		return fmt.Errorf("preview compiler cache %s: %w\n%s", action, err, strings.TrimSpace(string(output)))
	}
	return nil
}
