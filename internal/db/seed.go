package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// SeedConfig merepresentasikan struktur YAML data awal akun & kategori (D-14).
type SeedConfig struct {
	Accounts   []SeedAccount             `yaml:"accounts"`
	Categories map[string][]SeedCategory `yaml:"categories"`
}

type SeedAccount struct {
	Name    string `yaml:"name"`
	Default bool   `yaml:"default"`
}

type SeedCategory struct {
	Name          string   `yaml:"name"`
	Aliases       []string `yaml:"aliases"`
	MonthlyBudget *int64   `yaml:"monthly_budget"`
	Color         *string  `yaml:"color"`
}

// CategoryAlias memetakan alias kamus YAML ke nama & arah kategori kanonis.
type CategoryAlias struct {
	Name      string
	Direction string
}

// LoadSeedFile membaca dan memvalidasi berkas seed YAML.
func LoadSeedFile(path string) (SeedConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return SeedConfig{}, fmt.Errorf("gagal membaca seed YAML: %w", err)
	}
	return ParseSeedYAML(data)
}

// ParseSeedYAML mem-parse dan memvalidasi konten YAML seed.
func ParseSeedYAML(data []byte) (SeedConfig, error) {
	var cfg SeedConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return SeedConfig{}, fmt.Errorf("format seed YAML tidak valid: %w", err)
	}

	defaultCount := 0
	for i := range cfg.Accounts {
		cfg.Accounts[i].Name = strings.TrimSpace(cfg.Accounts[i].Name)
		if cfg.Accounts[i].Name == "" {
			return SeedConfig{}, errors.New("nama akun di seed YAML tidak boleh kosong")
		}
		if cfg.Accounts[i].Default {
			defaultCount++
		}
	}
	if defaultCount > 1 {
		return SeedConfig{}, errors.New("seed YAML hanya boleh memiliki maksimal satu akun default")
	}

	for dir, cats := range cfg.Categories {
		if !isValidDirection(dir) {
			return SeedConfig{}, fmt.Errorf("arah kategori %q di seed YAML tidak valid", dir)
		}
		for i := range cats {
			cats[i].Name = strings.TrimSpace(cats[i].Name)
			if cats[i].Name == "" {
				return SeedConfig{}, fmt.Errorf("nama kategori pada arah %q tidak boleh kosong", dir)
			}
			if cats[i].MonthlyBudget != nil && *cats[i].MonthlyBudget < 0 {
				return SeedConfig{}, fmt.Errorf("monthly_budget kategori %q tidak boleh negatif", cats[i].Name)
			}
		}
		cfg.Categories[dir] = cats
	}

	return cfg, nil
}

// ApplySeed menerapkan seed akun & kategori secara idempoten (INSERT OR IGNORE) tanpa menimpa perubahan pengguna.
func ApplySeed(ctx context.Context, conn *sql.DB, seed SeedConfig, now time.Time) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("gagal memulai transaksi seed: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	ts := now.Format(time.RFC3339)

	var existingDefault int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE is_default = 1`).Scan(&existingDefault); err != nil {
		return fmt.Errorf("gagal memeriksa akun default: %w", err)
	}

	for _, acc := range seed.Accounts {
		isDef := 0
		if acc.Default && existingDefault == 0 {
			isDef = 1
		}
		res, err := tx.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO accounts (name, is_default, created_at, updated_at) VALUES (?, ?, ?, ?)`,
			acc.Name, isDef, ts, ts,
		)
		if err != nil {
			return fmt.Errorf("gagal seed akun %q: %w", acc.Name, err)
		}
		if isDef == 1 {
			if n, _ := res.RowsAffected(); n == 1 {
				existingDefault = 1
			}
		}
	}

	for _, dir := range []string{"masuk", "keluar", "tabungan_investasi"} {
		for _, cat := range seed.Categories[dir] {
			var color any
			if cat.Color != nil && strings.TrimSpace(*cat.Color) != "" {
				color = strings.TrimSpace(*cat.Color)
			}
			var budget any
			if cat.MonthlyBudget != nil {
				budget = *cat.MonthlyBudget
			}
			if _, err := tx.ExecContext(
				ctx,
				`INSERT OR IGNORE INTO categories (name, direction, monthly_budget, color, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
				cat.Name, dir, budget, color, ts, ts,
			); err != nil {
				return fmt.Errorf("gagal seed kategori %q (%s): %w", cat.Name, dir, err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("gagal commit seed: %w", err)
	}
	return nil
}

// ExtractCategoryAliases mengumpulkan peta alias lowercase -> target kategori dari seed YAML.
func ExtractCategoryAliases(seed SeedConfig) map[string][]CategoryAlias {
	aliases := make(map[string][]CategoryAlias)
	for _, dir := range []string{"masuk", "keluar", "tabungan_investasi"} {
		for _, cat := range seed.Categories[dir] {
			target := CategoryAlias{Name: cat.Name, Direction: dir}
			for _, raw := range cat.Aliases {
				key := strings.ToLower(strings.TrimSpace(raw))
				if key == "" {
					continue
				}
				aliases[key] = append(aliases[key], target)
			}
		}
	}
	return aliases
}

func isValidDirection(dir string) bool {
	return dir == "masuk" || dir == "keluar" || dir == "tabungan_investasi"
}
