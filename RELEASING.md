# Releasing nclone

Releases are built and published by GitHub Actions (`.github/workflows/release.yml`) when a version tag is pushed.

## First time

1. Create an empty public repository on GitHub, without a README or license (they are here already).
2. In this folder:

   ```
   git init -b main
   git add .
   git commit -m "nclone v0.1.3"
   git remote add origin https://github.com/OWNER/REPOSITORY.git
   git push -u origin main
   ```

3. Check that the CI workflow passes in the repository's Actions tab, then release as below.

## Each release

1. Add a section for the new version at the top of `CHANGELOG.md`, headed `## vX.Y.Z`. That section becomes the release notes.
2. Commit, push to `main`, and wait for the CI workflow to pass.
3. Tag the commit and push the tag:

   ```
   git tag v0.1.3
   git push origin v0.1.3
   ```

4. The Release workflow then:
   - runs the tests,
   - builds `nclone-vX.Y.Z-OS-ARCH.zip` for windows, linux and darwin on amd64 and arm64, plus `SHA256SUMS.txt` (`scripts/build-release.sh`),
   - checks the Linux binary end to end against the Notion mock (`scripts/e2e.sh`),
   - creates the GitHub release with those files (`scripts/publish-release.sh`). A tag with a hyphen, such as `v0.2.0-rc1`, becomes a pre-release.

If the workflow fails for a passing reason (a network error, for example), re-run it from the Actions tab; when an earlier run already created the release, the re-run replaces its files. A re-run uses the same commit, so if the code needs a fix, delete the tag (and the release, if one was made) and tag the fixed commit, or use a new version.

## Notes

- Tags must look like `v1.2.3` or `v1.2.3-suffix`; other tags make the build fail before anything is published.
- The Go version used is the `toolchain` line in `go.mod`. Raise it when Go publishes security fixes: `go mod edit -toolchain=go1.26.N`.
- To follow a new rclone release, change the `github.com/rclone/rclone` version in `go.mod`, run `go mod tidy`, then the tests.
- `bash scripts/build-release.sh v1.2.3` builds the same zips locally (Linux or WSL, with go, zip and sha256sum). Two builds of the same commit with the same Go version give byte-for-byte identical zips, so a local build can be compared with a release's `SHA256SUMS.txt`.
