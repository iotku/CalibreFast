#!/usr/bin/env bash
# Builds the Fire TV app, signs it, installs it on a TV over the network and
# opens it. See "Installing the app" in docs/FIRETV.md.
#
#   android/deploy.sh 192.168.1.50    the TV's address; remembered for next time
#   android/deploy.sh                 the same TV again
#   android/deploy.sh --debug [...]   the debug build, beside the release one
#   android/deploy.sh --build-only    build and sign, install nothing
#
# Signed with the key in CF_ANDROID_KEYSTORE and CF_ANDROID_KEYSTORE_PASSWORD,
# else with this computer's Android debug key (~/.android/debug.keystore).
# A TV takes an update only when it's signed with the key it was installed with.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")"

APP=com.github.iotku.calibrefast.tv
GRADLE_NEEDS=9.6
ADDRESS_FILE=.tv-address # in .gitignore

die() {
    printf 'deploy: %s\n' "$*" >&2
    exit 1
}
step() { printf '\n==> %s\n' "$*"; }
usage() { sed -n '2,/^set /p' deploy.sh | sed -e '/^set /d' -e 's/^# \{0,1\}//'; }

build=release
install=1
address=
for arg in "$@"; do
    case $arg in
        --debug) build=debug ;;
        --build-only) install= ;;
        -h | --help) usage; exit 0 ;;
        -*) usage >&2; die "unknown option $arg" ;;
        *)
            [ -z "$address" ] || die "one address at a time, not both $address and $arg"
            address=$arg
            ;;
    esac
done

# ---- the tools ---------------------------------------------------------------

if [ -z "${ANDROID_HOME:-}" ]; then
    for dir in /opt/homebrew/share/android-commandlinetools /usr/local/share/android-commandlinetools "$HOME/Library/Android/sdk" "$HOME/Android/Sdk"; do
        [ -d "$dir/build-tools" ] && ANDROID_HOME=$dir && break
    done
fi
[ -n "${ANDROID_HOME:-}" ] || die "Android's tools weren't found: set ANDROID_HOME to their folder"
export ANDROID_HOME

tools=$(sed -n 's/.*buildToolsVersion = "\(.*\)".*/\1/p' tv/build.gradle.kts)
apksigner=$ANDROID_HOME/build-tools/$tools/apksigner
[ -x "$apksigner" ] || die "no build tools $tools in $ANDROID_HOME: sdkmanager \"build-tools;$tools\""

adb=$(command -v adb || true)
[ -n "$adb" ] || adb=$ANDROID_HOME/platform-tools/adb
[ -z "$install" ] || [ -x "$adb" ] || die "adb wasn't found: sdkmanager \"platform-tools\""

new_enough() {
    local major minor
    IFS=. read -r major minor _ <<<"$1"
    minor=${minor%%[!0-9]*}
    [ "$major" -gt "${GRADLE_NEEDS%.*}" ] || { [ "$major" -eq "${GRADLE_NEEDS%.*}" ] && [ "${minor:-0}" -ge "${GRADLE_NEEDS#*.}" ]; }
}
# The one on the PATH may be too old for the Android plugin: then one that
# another project's wrapper downloaded.
gradle=
for g in "$(command -v gradle || true)" "$HOME"/.gradle/wrapper/dists/gradle-*/*/gradle-*/bin/gradle; do
    [ -x "$g" ] || continue
    version=$("$g" --version 2>/dev/null | sed -n 's/^Gradle \([0-9][0-9.]*\).*/\1/p')
    if [ -n "$version" ] && new_enough "$version"; then
        gradle=$g
        break
    fi
done
[ -n "$gradle" ] || die "Gradle $GRADLE_NEEDS or later is needed, and wasn't found"

# ---- the TV ------------------------------------------------------------------

# Before building: a TV that's off is known at once.
if [ -n "$install" ]; then
    if [ -z "$address" ] && [ -f "$ADDRESS_FILE" ]; then
        address=$(cat "$ADDRESS_FILE")
    fi
    [ -n "$address" ] || die "which TV? Its address is on it, under Settings, My Fire TV, About, Network: android/deploy.sh ADDRESS"
    case $address in
        *[!A-Za-z0-9.:-]*) die "not an address: $address" ;;
        *:*) ;;
        *) address=$address:5555 ;;
    esac
    step "Connecting to $address"
    # It says "failed" and still exits 0, so the state is what counts.
    "$adb" connect "$address" || true
    state=$("$adb" -s "$address" get-state 2>&1 || true)
    case $state in
        device) ;;
        *unauthorized*) die "accept the prompt on the TV (tick \"Always allow\"), then run this again" ;;
        *) die "no answer from $address. Is the TV on, on this network, with ADB Debugging on (Settings, My Fire TV, Developer Options)?" ;;
    esac
    printf '%s\n' "$address" >"$ADDRESS_FILE"
fi

# ---- build and sign ----------------------------------------------------------

step "Building the $build app (Gradle $version)"
if [ "$build" = debug ]; then
    APP=$APP.debug
    "$gradle" -q :tv:assembleDebug
    apk=tv/build/outputs/apk/debug/tv-debug.apk
    signed_with="this computer's debug key"
elif [ -n "${CF_ANDROID_KEYSTORE:-}" ]; then
    [ -f "$CF_ANDROID_KEYSTORE" ] || die "CF_ANDROID_KEYSTORE: no file $CF_ANDROID_KEYSTORE"
    "$gradle" -q :tv:assembleRelease
    apk=tv/build/outputs/apk/release/tv-release.apk
    signed_with=$CF_ANDROID_KEYSTORE
else
    # validateSigningDebug makes the debug key if there's none yet.
    "$gradle" -q :tv:validateSigningDebug :tv:assembleRelease
    apk=tv/build/calibrefast-tv.apk
    # Every Android debug key has this password.
    "$apksigner" sign --ks "$HOME/.android/debug.keystore" --ks-pass pass:android --out "$apk" \
        tv/build/outputs/apk/release/tv-release-unsigned.apk 2>/dev/null || die "signing failed"
    signed_with=$HOME/.android/debug.keystore
fi
"$apksigner" verify "$apk" 2>/dev/null || die "$apk isn't signed properly"
echo "android/$apk, signed with $signed_with"
[ -n "$install" ] || exit 0

# ---- install -----------------------------------------------------------------

step "Installing on $address"
if ! out=$("$adb" -s "$address" install -r "$apk" 2>&1); then
    printf '%s\n' "$out" >&2
    case $out in
        *UPDATE_INCOMPATIBLE* | *signatures\ do\ not\ match*)
            die "the app on the TV was signed with another key. Use that key, or remove the app first, which signs the TV out: adb -s $address uninstall $APP" ;;
        *VERSION_DOWNGRADE*)
            die "the TV has a newer version (versionCode in android/tv/build.gradle.kts)" ;;
    esac
    die "not installed"
fi
"$adb" -s "$address" shell am start -n "$APP/com.github.iotku.calibrefast.tv.MainActivity" </dev/null >/dev/null
echo "Installed and opened: $("$adb" -s "$address" shell dumpsys package "$APP" </dev/null | sed -n 's/^ *versionName=/version /p' | head -1 | tr -d '\r')"
