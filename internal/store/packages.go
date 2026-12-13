// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/soupyframe/ngcdb/internal/pkgver"
	"github.com/soupyframe/ngcdb/internal/schema"
)

// Package is one entry of the software catalogue: a name, version,
// architecture and repository. Version holds everything the package manager
// prints, epoch and release included ("1:3.0.7-27.el9").
type Package struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Arch    string `json:"arch,omitempty"`
	Repo    string `json:"repo,omitempty"`
}

func comparePackages(a, b Package) int {
	return cmp.Or(strings.Compare(a.Name, b.Name), pkgver.Compare(a.Version, b.Version),
		strings.Compare(a.Version, b.Version), strings.Compare(a.Arch, b.Arch), strings.Compare(a.Repo, b.Repo))
}

// maxPackageField bounds each package field, which keeps the catalogue's
// unique index within btree limits.
const maxPackageField = 512

func checkPackage(i int, p Package) []string {
	var errs []string
	if p.Name == "" || p.Version == "" {
		errs = append(errs, fmt.Sprintf("packages[%d]: name and version are required", i))
	}
	for field, v := range map[string]string{"name": p.Name, "version": p.Version, "arch": p.Arch, "repo": p.Repo} {
		if len(v) > maxPackageField {
			errs = append(errs, fmt.Sprintf("packages[%d]: %s is longer than %d bytes", i, field, maxPackageField))
		}
	}
	slices.Sort(errs)
	return errs
}

// PackageChange counts what ReplacePackages changed.
type PackageChange struct {
	Added   int
	Removed int
}

// ReplacePackages makes pkgs the list of packages a.Source reports on CI
// ciID: packages not reported before are added (first seen now), packages
// no longer reported are removed, the rest are left alone. Other sources'
// lists are not touched. A change is one change_log entry on the CI whose
// diff has the field "packages", the removed packages as old and the added
// ones as new (an upgrade is one of each). Sending the same list again
// writes nothing.
func (s *Store) ReplacePackages(ctx context.Context, a Actor, ciID string, pkgs []Package) (PackageChange, error) {
	var ch PackageChange
	var problems schema.Problems
	want := make(map[Package]bool, len(pkgs))
	for i, p := range pkgs {
		problems = append(problems, checkPackage(i, p)...)
		want[p] = true
	}
	if len(problems) > 0 {
		return ch, problems
	}
	err := s.InTx(ctx, func(tx *Store) error {
		if _, err := scanCIRow(tx.db.QueryRow(ctx, `SELECT `+ciCols+` FROM ci WHERE id = $1 FOR NO KEY UPDATE`, ciID)); err != nil {
			return err
		}
		rows, err := tx.db.Query(ctx,
			`SELECT p.id, p.name, p.version, p.arch, p.repo
			   FROM host_package hp JOIN software_package p ON p.id = hp.package_id
			  WHERE hp.ci_id = $1 AND hp.source = $2`, ciID, a.Source)
		if err != nil {
			return err
		}
		have := map[Package]int64{}
		for rows.Next() {
			var id int64
			var p Package
			if err := rows.Scan(&id, &p.Name, &p.Version, &p.Arch, &p.Repo); err != nil {
				rows.Close()
				return err
			}
			have[p] = id
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		var added, removed []Package
		var removedIDs []int64
		for p := range want {
			if _, ok := have[p]; !ok {
				added = append(added, p)
			}
		}
		for p, id := range have {
			if !want[p] {
				removed = append(removed, p)
				removedIDs = append(removedIDs, id)
			}
		}
		if len(added) == 0 && len(removed) == 0 {
			return nil
		}
		slices.SortFunc(added, comparePackages)
		slices.SortFunc(removed, comparePackages)

		if len(added) > 0 {
			cols := packageColumns(added)
			if _, err := tx.db.Exec(ctx,
				`INSERT INTO software_package (name, version, arch, repo)
				 SELECT * FROM unnest($1::text[], $2::text[], $3::text[], $4::text[])
				 ON CONFLICT DO NOTHING`, cols...); err != nil {
				return mapPgError(err)
			}
			if _, err := tx.db.Exec(ctx,
				`INSERT INTO host_package (ci_id, source, package_id)
				 SELECT $5, $6, p.id
				   FROM unnest($1::text[], $2::text[], $3::text[], $4::text[]) AS u (name, version, arch, repo)
				   JOIN software_package p USING (name, version, arch, repo)`,
				append(cols, ciID, a.Source)...); err != nil {
				return mapPgError(err)
			}
		}
		if len(removedIDs) > 0 {
			if _, err := tx.db.Exec(ctx,
				`DELETE FROM host_package WHERE ci_id = $1 AND source = $2 AND package_id = ANY ($3)`,
				ciID, a.Source, removedIDs); err != nil {
				return err
			}
		}
		if _, err := tx.db.Exec(ctx, `UPDATE ci SET updated_at = now() WHERE id = $1`, ciID); err != nil {
			return err
		}
		fd := FieldDiff{Field: "packages", Kind: string(schema.Observed), Source: a.Source}
		if len(removed) > 0 {
			fd.Old, _ = json.Marshal(removed)
		}
		if len(added) > 0 {
			fd.New, _ = json.Marshal(added)
		}
		ch = PackageChange{Added: len(added), Removed: len(removed)}
		return tx.logChange(ctx, a, EntityCI, ciID, OpUpdate, []string{ciID}, []FieldDiff{fd})
	})
	if err != nil {
		return PackageChange{}, err
	}
	return ch, nil
}

// packageColumns returns the packages as four parallel arrays (name,
// version, arch, repo) for unnest.
func packageColumns(pkgs []Package) []any {
	names, versions, arches, repos := make([]string, len(pkgs)), make([]string, len(pkgs)), make([]string, len(pkgs)), make([]string, len(pkgs))
	for i, p := range pkgs {
		names[i], versions[i], arches[i], repos[i] = p.Name, p.Version, p.Arch, p.Repo
	}
	return []any{names, versions, arches, repos}
}

// InstalledPackage is a package on a CI, as one source reports it.
type InstalledPackage struct {
	Package
	Source    string    `json:"source"`
	FirstSeen time.Time `json:"first_seen"`
}

// CIPackages returns the packages reported on a CI, by name and version.
func (s *Store) CIPackages(ctx context.Context, ciID string) ([]InstalledPackage, error) {
	if _, err := scanCIRow(s.db.QueryRow(ctx, `SELECT `+ciCols+` FROM ci WHERE id = $1`, ciID)); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx,
		`SELECT p.name, p.version, p.arch, p.repo, hp.source, hp.first_seen
		   FROM host_package hp JOIN software_package p ON p.id = hp.package_id
		  WHERE hp.ci_id = $1`, ciID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InstalledPackage{}
	for rows.Next() {
		var ip InstalledPackage
		if err := rows.Scan(&ip.Name, &ip.Version, &ip.Arch, &ip.Repo, &ip.Source, &ip.FirstSeen); err != nil {
			return nil, err
		}
		out = append(out, ip)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b InstalledPackage) int {
		return cmp.Or(comparePackages(a.Package, b.Package), strings.Compare(a.Source, b.Source))
	})
	return out, nil
}

// PackageName is a package name installed on some CIs, with how many.
type PackageName struct {
	Name string `json:"name"`
	CIs  int    `json:"cis"`
}

// MaxPackageNames bounds PackageNames.
const MaxPackageNames = 200

// PackageNames lists the package names installed on non-retired CIs (of
// the given types; none means any) that contain q, ignoring case: the
// names most CIs have first, then by name, at most limit (1 to
// MaxPackageNames, default 20). A name that equals q, ignoring case, comes
// first whatever its count, so an editor can tell a name no CI has from
// one that is merely rare.
func (s *Store) PackageNames(ctx context.Context, q string, types []string, limit int) ([]PackageName, error) {
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, MaxPackageNames)
	pattern := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(q) + "%"
	rows, err := s.db.Query(ctx,
		`SELECT p.name, count(DISTINCT hp.ci_id)
		   FROM software_package p
		   JOIN host_package hp ON hp.package_id = p.id
		   JOIN ci ON ci.id = hp.ci_id
		  WHERE p.name ILIKE $1 AND ci.status <> 'retired'
		    AND (cardinality($2::text[]) = 0 OR ci.type = ANY ($2))
		  GROUP BY p.name
		  ORDER BY lower(p.name) = lower($3) DESC, 2 DESC, p.name
		  LIMIT $4`, pattern, nonNil(types), q, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PackageName{}
	for rows.Next() {
		var n PackageName
		if err := rows.Scan(&n.Name, &n.CIs); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// PackageQuery selects package installs. Name or NamePrefix is required.
// Version bounds compare with pkgver (rpm/dpkg ordering); empty means no
// bound. Statuses limits the CIs' statuses; empty means every status but
// retired.
type PackageQuery struct {
	Name       string
	NamePrefix string
	Version    string // exactly this version string
	VersionLT  string
	VersionLE  string
	VersionGT  string
	VersionGE  string
	Type       string // CI type
	Statuses   []string
	Limit      int // 0 means DefaultPackageLimit
}

// DefaultPackageLimit and MaxPackageLimit bound FindPackages.
const (
	DefaultPackageLimit = 1000
	MaxPackageLimit     = 100000
)

// PackageInstall is one package on one CI, from one source.
type PackageInstall struct {
	CI        Link      `json:"ci"`
	Package   Package   `json:"package"`
	Source    string    `json:"source"`
	FirstSeen time.Time `json:"first_seen"`
}

// FindPackages answers "which CIs have package X (in versions Y)": installs
// by package name, version, then CI name.
func (s *Store) FindPackages(ctx context.Context, q PackageQuery) ([]PackageInstall, error) {
	if (q.Name == "") == (q.NamePrefix == "") {
		return nil, schema.Problems{"give one of name and name_prefix"}
	}
	for _, st := range q.Statuses {
		if err := checkStatus(st); err != nil {
			return nil, err
		}
	}
	limit := q.Limit
	if limit <= 0 {
		limit = DefaultPackageLimit
	}
	limit = min(limit, MaxPackageLimit)
	rows, err := s.db.Query(ctx,
		`SELECT ci.id, ci.type, ci.name, ci.status, p.name, p.version, p.arch, p.repo, hp.source, hp.first_seen
		   FROM software_package p
		   JOIN host_package hp ON hp.package_id = p.id
		   JOIN ci ON ci.id = hp.ci_id
		  WHERE (p.name = $1 OR ($2 <> '' AND left(p.name, length($2)) = $2))
		    AND ($3 = '' OR p.version = $3)
		    AND ($4 = '' OR ci.type = $4)
		    AND (CASE WHEN cardinality($5::text[]) = 0 THEN ci.status <> 'retired' ELSE ci.status = ANY ($5) END)`,
		q.Name, q.NamePrefix, q.Version, q.Type, nonNil(q.Statuses))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PackageInstall{}
	for rows.Next() {
		var pi PackageInstall
		if err := rows.Scan(&pi.CI.ID, &pi.CI.Type, &pi.CI.Name, &pi.CI.Status,
			&pi.Package.Name, &pi.Package.Version, &pi.Package.Arch, &pi.Package.Repo, &pi.Source, &pi.FirstSeen); err != nil {
			return nil, err
		}
		if q.matchVersion(pi.Package.Version) {
			out = append(out, pi)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b PackageInstall) int {
		return cmp.Or(comparePackages(a.Package, b.Package), strings.Compare(a.CI.Name, b.CI.Name),
			strings.Compare(a.CI.ID, b.CI.ID), strings.Compare(a.Source, b.Source))
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (q PackageQuery) matchVersion(v string) bool {
	return (q.VersionLT == "" || pkgver.Compare(v, q.VersionLT) < 0) &&
		(q.VersionLE == "" || pkgver.Compare(v, q.VersionLE) <= 0) &&
		(q.VersionGT == "" || pkgver.Compare(v, q.VersionGT) > 0) &&
		(q.VersionGE == "" || pkgver.Compare(v, q.VersionGE) >= 0)
}

// LoadPackageVersions fills each CI's Packages: the versions of every
// package it has, from any source, keyed by lower-cased name and sorted
// (package filters, pkg.<name>). One query for all the CIs.
func (s *Store) LoadPackageVersions(ctx context.Context, cis []CI) error {
	if len(cis) == 0 {
		return nil
	}
	idx := make(map[string]int, len(cis))
	ids := make([]string, len(cis))
	for i := range cis {
		cis[i].Packages = map[string][]string{}
		idx[cis[i].ID] = i
		ids[i] = cis[i].ID
	}
	rows, err := s.db.Query(ctx,
		`SELECT DISTINCT hp.ci_id, lower(sp.name), sp.version
		   FROM host_package hp JOIN software_package sp ON sp.id = hp.package_id
		  WHERE hp.ci_id = ANY ($1::uuid[])`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name, version string
		if err := rows.Scan(&id, &name, &version); err != nil {
			return err
		}
		p := cis[idx[id]].Packages
		if !slices.Contains(p[name], version) {
			p[name] = append(p[name], version)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range cis {
		for _, vs := range cis[i].Packages {
			slices.SortFunc(vs, pkgver.Compare)
		}
	}
	return nil
}
