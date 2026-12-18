package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

func DBConnections(service string, lookup func(string) (string, bool)) (budget int, ok bool, err error) {
	name := strings.ToUpper(service) + "_DB_CONNECTIONS_MAX"
	v, _ := lookup(name)
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, false, fmt.Errorf("%s: %q is not an integer >= 1", name, v)
	}
	return n, true, nil
}

func PoolConfig(url, service string, budget int, ok bool, fixed int) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("database url: %w", err)
	}
	if !ok {
		return cfg, nil
	}
	maxConns := budget - fixed
	if maxConns < 2 {
		return nil, fmt.Errorf("%s_DB_CONNECTIONS_MAX: budget %d is below %d (%d fixed connections + a pool of at least 2)", strings.ToUpper(service), budget, fixed+2, fixed)
	}
	if maxConns > math.MaxInt32 {
		return nil, fmt.Errorf("%s_DB_CONNECTIONS_MAX: budget %d is above %d", strings.ToUpper(service), budget, math.MaxInt32)
	}
	cfg.MaxConns = int32(maxConns)
	return cfg, nil
}
