// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
)

// choices is what the user chooses in a kubeconfig.
type choices struct {
	Current  string `json:"current-context"`
	Contexts []struct {
		Name    string `json:"name"`
		Context struct {
			Namespace string `json:"namespace"`
		} `json:"context"`
	} `json:"contexts"`
}

// keepChoices gives the kubeconfig in file newFile the choices in oldFile.
func keepChoices(oldFile, newFile string, view func(file string) ([]byte, error)) error {
	var old choices
	out, err := view(oldFile)
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.Exited():
		// kubectl ran and cannot read it: the user broke it, and has chosen nothing in it.
	case err != nil:
		return fmt.Errorf("kubectl config view: %w", err)
	default:
		if err := json.Unmarshal(out, &old); err != nil {
			return fmt.Errorf("kubectl config view: %w", err)
		}
	}
	b, err := os.ReadFile(newFile)
	if err != nil {
		return err
	}
	if b, err = apply(old, b); err != nil {
		return fmt.Errorf("%s: %w", newFile, err)
	}
	// Not made if it is gone: what started this was interrupted, and a later run has cleaned up.
	f, err := os.OpenFile(newFile, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	return errors.Join(err, f.Close())
}

// apply returns the kubeconfig (JSON) with the choices made in old, and everything else as it was.
func apply(old choices, kubeconfig []byte) ([]byte, error) {
	var config map[string]any
	if err := json.Unmarshal(kubeconfig, &config); err != nil {
		return nil, err
	}
	if config == nil {
		return nil, errors.New("not a kubeconfig")
	}
	config["current-context"] = old.Current
	namespaces := map[string]string{}
	for _, c := range old.Contexts {
		namespaces[c.Name] = c.Context.Namespace
	}
	contexts, _ := config["contexts"].([]any)
	for _, c := range contexts {
		entry, _ := c.(map[string]any)
		name, _ := entry["name"].(string)
		context, _ := entry["context"].(map[string]any)
		if context == nil {
			return nil, fmt.Errorf("context %q is not one", name)
		}
		// A context without a namespace in old keeps the new one's.
		if ns := namespaces[name]; ns != "" {
			context["namespace"] = ns
		}
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(config)
	return b.Bytes(), err
}
