#!/usr/bin/env python3
"""Fills in docs/updates.json, the manifest the TV and Android apps read for in-app updates.

    scripts/update-manifest.py tv NucFlixFireTV/build/NucFlix.apk --notes "Faster channel switching."
    scripts/update-manifest.py android NucFlixAndroid/app/build/outputs/apk/release/app-release.apk --notes "..."

Reads the APK's package, versionCode, versionName and minSdk (aapt2), its SHA-256 and size, and points the entry at
the asset of the GitHub release the APK will be uploaded to (firetv-v<versionName> / android-v<versionName>, asset
NucFlix-TV.apk / NucFlix-Android.apk). Upload the APK there before pushing the manifest: the apps download the URL and
check the SHA-256. Refuses APKs signed with a debug key, since they can't update a published install.
"""
import argparse
import glob
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys

REPO = "pri-te-sh/NUCFLIX"
APPS = {
    "tv": {"package": "com.pritesh.nucflix", "tag": "firetv-v", "asset": "NucFlix-TV.apk"},
    "android": {"package": "com.pritesh.nucflix.phone", "tag": "android-v", "asset": "NucFlix-Android.apk"},
}
ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def sdk_tool(name):
    """Newest build-tools copy of aapt2/apksigner from ANDROID_SDK, the Android Studio SDK or the Xamarin SDK."""
    roots = [os.environ.get("ANDROID_SDK"), os.environ.get("ANDROID_HOME"),
             os.path.expanduser("~/Library/Android/sdk"),
             os.path.expanduser("~/Library/Developer/Xamarin/android-sdk-macosx")]
    for root in filter(None, roots):
        found = sorted(glob.glob(os.path.join(root, "build-tools", "*", name)),
                       key=lambda p: [int(x) if x.isdigit() else 0 for x in re.split(r"[.-]", p.split(os.sep)[-2])])
        if found:
            return found[-1]
    return shutil.which(name)


def badging(apk):
    aapt2 = sdk_tool("aapt2")
    if not aapt2:
        sys.exit("aapt2 not found: set ANDROID_SDK to your Android SDK")
    out = subprocess.run([aapt2, "dump", "badging", apk], capture_output=True, text=True, check=True).stdout
    pkg = re.search(r"package: name='([^']+)' versionCode='(\d+)' versionName='([^']*)'", out)
    sdk = re.search(r"(?:minSdkVersion|sdkVersion):'(\d+)'", out)
    if not pkg:
        sys.exit("Couldn't read the APK's package info")
    return pkg.group(1), int(pkg.group(2)), pkg.group(3), int(sdk.group(1)) if sdk else 0


def signer(apk):
    apksigner = sdk_tool("apksigner")
    if not apksigner:
        return None
    out = subprocess.run([apksigner, "verify", "--print-certs", apk], capture_output=True, text=True)
    if out.returncode != 0:
        sys.exit("apksigner: the APK isn't validly signed\n" + out.stderr)
    return out.stdout


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("app", choices=APPS)
    p.add_argument("apk")
    p.add_argument("--notes", default="", help="what's new, one or two short sentences (shown in the update dialog)")
    p.add_argument("--tag", help="GitHub release tag (default firetv-v<versionName> / android-v<versionName>)")
    p.add_argument("--url", help="download URL instead of the GitHub release asset (local testing)")
    p.add_argument("--manifest", default=os.path.join(ROOT, "docs", "updates.json"))
    p.add_argument("--allow-debug-key", action="store_true", help="accept a debug-signed APK (local testing)")
    a = p.parse_args()

    app = APPS[a.app]
    package, version_code, version_name, min_sdk = badging(a.apk)
    if package != app["package"]:
        sys.exit(f"{a.apk} is {package}, not the {a.app} app ({app['package']})")
    certs = signer(a.apk)
    if certs and "CN=Android Debug" in certs and not a.allow_debug_key:
        sys.exit("The APK is signed with a debug key, so it can't update installed copies. "
                 "Build it with the release key (see README), or pass --allow-debug-key for a local test.")

    data = open(a.apk, "rb").read()
    tag = a.tag or app["tag"] + version_name
    url = a.url or f"https://github.com/{REPO}/releases/download/{tag}/{app['asset']}"

    manifest = {"apps": {}}
    if os.path.exists(a.manifest):
        with open(a.manifest) as f:
            manifest = json.load(f)
    old = manifest.setdefault("apps", {}).get(a.app, {})
    if old.get("versionCode", 0) >= version_code:
        print(f"Warning: the manifest already has versionCode {old['versionCode']}; apps only update to a higher one "
              f"(this APK is {version_code}). Bump versionCode before releasing.", file=sys.stderr)
    manifest["apps"][a.app] = {
        "versionCode": version_code,
        "versionName": version_name,
        "minSdk": min_sdk,
        "url": url,
        "size": len(data),
        "sha256": hashlib.sha256(data).hexdigest(),
        # Re-running for the same version keeps its notes unless new ones are given.
        "notes": a.notes or (old.get("notes", "") if old.get("versionCode") == version_code else ""),
    }
    with open(a.manifest, "w") as f:
        json.dump(manifest, f, indent=2)
        f.write("\n")
    print(f"{a.app}: {version_name} (versionCode {version_code}) → {url}")
    print(f"sha256 {manifest['apps'][a.app]['sha256']}, {len(data)} bytes. Wrote {a.manifest}")


if __name__ == "__main__":
    main()
