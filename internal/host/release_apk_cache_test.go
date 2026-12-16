package host

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestAPKDigestRestartCache(t *testing.T) {
	for _, format := range []apkCatalogFormat{releaseManifestAPK, gradleMetadataAPK} {
		name := "remote-code-v1.0.0.apk"
		if format == gradleMetadataAPK {
			name = "app-release.apk"
		}
		t.Run(name, func(t *testing.T) {
			a := &App{DataDir: t.TempDir(), Config: Config{Token: NewID()}}
			// Windows runners can use a short alias for TEMP. The digest cache
			// requires a canonical APK directory, just like the installed app.
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path, pointer := filepath.Join(dir, name), filepath.Join(dir, "metadata.json")
			data := bytes.Repeat([]byte("a"), 8192)
			want := fileDigest(data)
			manifest := M{"schemaVersion": 1, "repository": releaseRepository, "platform": "android", "applicationId": releaseApplicationID,
				"versionName": "1.0.0", "versionCode": 1, "apk": M{"name": name, "bytes": len(data), "sha256": want}}
			if format == gradleMetadataAPK {
				manifest = M{"applicationId": releaseApplicationID, "variantName": "release",
					"elements": []M{{"versionName": "1.0.0", "versionCode": 1, "outputFile": name}}}
			}
			if err := atomicJSON(pointer, manifest); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			restart := func(cache *App) releaseAPKCatalogEntry {
				s := releaseAPKState{catalog: make(map[apkCatalogKey]releaseAPKCatalogEntry)}
				return s.catalogAPK(pointer, format, cache)
			}
			first := restart(a)
			if S(first.info, "sha256") != want {
				t.Fatal("failed initial verification")
			}
			cachePath := startupCachePath(a.DataDir, apkDigestCache, path)
			before, err := os.Stat(cachePath)
			if stamp, ok := stampStartupFile(path, first.file); ok && stamp.Changed > 0 && first.verified != stamp {
				t.Fatal("missed a cacheable file generation")
			}
			if first.verified.Changed > 0 {
				if err != nil {
					t.Fatal(err)
				}
				warm := restart(a)
				after, err := os.Stat(cachePath)
				if err != nil || !sameReleaseFile(before, after) || S(warm.info, "sha256") != want {
					t.Fatal("restart did not reuse the authenticated digest")
				}
				f := warm.openAPK()
				if f == nil {
					t.Fatal("unchanged file rejected")
				}
				f.Close()
				var hint apkDigestHint
				if !loadStartupCache(a.DataDir, apkDigestCache, path, &hint) {
					t.Fatal("missing digest proof")
				}
				// A valid outer checksum cannot substitute for authentication.
				hint.Digest = fileDigest([]byte("untrusted"))
				saveStartupCache(a.DataDir, apkDigestCache, path, hint)
				if S(restart(a).info, "sha256") != want || restart(nil).verified.Changed != 0 {
					t.Fatal("accepted a forged digest or cached an explicit override")
				}
				if format == releaseManifestAPK {
					providerMap(manifest["apk"])["sha256"] = hint.Digest
					if err := atomicJSON(pointer, manifest); err != nil {
						t.Fatal(err)
					}
					if restart(a).info != nil {
						t.Fatal("reused a digest after a manifest change")
					}
					providerMap(manifest["apk"])["sha256"] = want
					if err := atomicJSON(pointer, manifest); err != nil {
						t.Fatal(err)
					}
				}
			} else if !os.IsNotExist(err) {
				t.Fatal("cached a digest without a reliable change indicator")
			}

			// Modify bytes outside the sampled regions, preserving size and mtime.
			data[1024]++
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, first.file.ModTime(), first.file.ModTime()); err != nil {
				t.Fatal(err)
			}
			if f := first.openAPK(); f != nil {
				f.Close()
				t.Fatal("served a modified APK")
			}
			updated := restart(a)
			if format == releaseManifestAPK && updated.info != nil ||
				format == gradleMetadataAPK && S(updated.info, "sha256") != fileDigest(data) {
				t.Fatal("same-size rewrite reused the previous digest")
			}
		})
	}
}
