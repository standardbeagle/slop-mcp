package config

import (
	"fmt"
	"time"
)

// Validate reports a setting of the entry that slop-mcp cannot use, naming the
// MCP, the file and the value. The entry is refused when the MCP connects, not
// when the file is read: one bad entry must not take the other servers with it.
func (c MCPConfig) Validate() error {
	if c.Timeout != "" {
		if err := positiveDuration(c.Timeout); err != nil {
			return c.invalid("timeout", c.Timeout, err)
		}
	}
	if c.HealthCheckInterval != "" && c.HealthCheckInterval != "0" { // "0" turns the check off
		if err := positiveDuration(c.HealthCheckInterval); err != nil {
			return c.invalid("health_check_interval", c.HealthCheckInterval, err)
		}
	}
	return nil
}

func positiveDuration(value string) error {
	d, err := time.ParseDuration(value)
	if err != nil {
		return fmt.Errorf(`write a number with its unit, such as "30s" or "2m"`)
	}
	if d <= 0 {
		return fmt.Errorf("it must be more than zero")
	}
	return nil
}

func (c MCPConfig) invalid(property, value string, why error) error {
	where := ""
	switch c.Source {
	case SourceUser:
		where = " in " + UserConfigPath()
	case SourceProject:
		where = " in " + ProjectConfigFile
	case SourceLocal:
		where = " in " + LocalConfigFile
	}
	return fmt.Errorf("mcp %q%s: invalid %s %q: %w", c.Name, where, property, value, why)
}
