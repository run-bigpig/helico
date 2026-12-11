#!/usr/bin/env bash
set -euo pipefail

wails=${WAILS3:-wails3}
if [[ "$("$wails" version 2>&1)" != v3.1.0 ]]; then
    echo 'Helico mobile requires the Wails v3.1.0 CLI (set WAILS3 if needed).' >&2
    exit 1
fi

case ${1:?expected android or ios} in
    android)
        staging=$(mktemp -d "${TMPDIR:-/tmp}/helico-wails-assets.XXXXXXXX")
        trap 'rm -rf "$staging"' EXIT
        "$wails" generate build-assets -dir "$staging" -name helico -binaryname helico \
            -productname Helico -productidentifier dev.helico.mobile -productversion 1.0.0 -silent
        mkdir -p build/android
        cp -R "$staging/android/." build/android/
        java=build/android/app/src/main/java/com/wails/app
        cp build/native/android/HelicoNative.java "$java/"
        cp build/native/android/AndroidManifest.xml build/android/app/src/main/
        cp build/native/android/file_paths.xml build/android/app/src/main/res/xml/
        sed -e '/super.onCreate(savedInstanceState);/a\
        new HelicoNative(this);' \
            -e '/webView.setWebViewClient(new WebViewClient() {/a\
            @Override public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest request) {\
                return HelicoNative.restrictNavigation(MainActivity.this, request);\
            }' \
            -e '/public class MainActivity extends AppCompatActivity {/a\
    @Override public Object onRetainCustomNonConfigurationInstance() { return bridge; }' \
            -e 's/bridge = new WailsBridge(this);/bridge = HelicoNative.bridgeFor(this);/' \
            -e 's/bridge.shutdown();/if (!isChangingConfigurations()) bridge.shutdown();/' \
            -e '/String devURL = WailsBridge.devServerURL(this);/,+1d' \
            -e '/if (DEBUG) Log.d(TAG, "Wails API call: /d' \
            "$java/MainActivity.java" > "$staging/MainActivity.java"
        mv "$staging/MainActivity.java" "$java/MainActivity.java"
        sed -e '/if (DEBUG) Log.d(TAG, "Invoke called: /d' \
            -e '/if (DEBUG) Log.d(TAG, "InvokeAsync called: /d' \
            "$java/WailsJSBridge.java" > "$staging/WailsJSBridge.java"
        mv "$staging/WailsJSBridge.java" "$java/WailsJSBridge.java"
        sed -e '/private final Activity activity;/c\
    private volatile Activity activity;\
    void attachActivity(Activity host) { activity = host; }' \
            -e '/if (DEBUG) Log.d(TAG, "Message from JS: /d' \
            -e '/if (DEBUG) Log.d(TAG, "Runtime call: /d' \
            -e '/String server = devServerURL(activity);/,+5d' \
            "$java/WailsBridge.java" > "$staging/WailsBridge.java"
        mv "$staging/WailsBridge.java" "$java/WailsBridge.java"
        sed -e 's/applicationId = .*$/applicationId = "dev.helico.mobile"/' \
            -e 's/minSdk = .*$/minSdk = 24/' \
            -e 's/versionCode = .*$/versionCode = (System.getenv("HELICO_MOBILE_BUILD") ?: "2").toInteger()/' \
            -e 's/versionName = .*$/versionName = System.getenv("HELICO_MOBILE_VERSION") ?: "1.0.0"/' \
            -e 's/abiFilters .*$/abiFilters(*((System.getenv("HELICO_ANDROID_ABIS") ?: "arm64-v8a,x86_64").split(",")))/' \
            -e '/^dependencies {/a\
    implementation "com.journeyapps:zxing-android-embedded:4.3.0"' \
            build/android/app/build.gradle > "$staging/build.gradle"
        mv "$staging/build.gradle" build/android/app/build.gradle
        find build/android/app/src/main/res -type d -name 'mipmap-*' ! -name '*-v26' | while IFS= read -r density; do
            cp ../../build/linux/helico.png "$density/ic_launcher.png"
            cp ../../build/linux/helico.png "$density/ic_launcher_round.png"
        done
        chmod +x build/android/gradlew
        "$wails" android overlay:gen -out build/android/overlay.json -config build/config.yml
        ;;
    ios)
        "$wails" ios xcode:gen -outdir build/ios/xcode -config build/config.yml
        "$wails" ios overlay:gen -out build/ios/xcode/overlay.json -config build/config.yml
        cp build/native/ios/main.m build/ios/xcode/main/main.m
        cp build/native/ios/Info.plist build/ios/xcode/main/Info.plist
        icons=build/ios/xcode/main/Assets.xcassets/AppIcon.appiconset
        find "$icons" -name 'icon-*.png' ! -name 'icon-1024.png' -delete
        cp build/native/ios/AppIcon.json "$icons/Contents.json"
        cp ../mobile/assets/icon.png "$icons/icon-1024.png"
        project=build/ios/xcode/main.xcodeproj/project.pbxproj
        sed -e 's/CODE_SIGNING_ALLOWED = NO;/CODE_SIGN_STYLE = Automatic; CURRENT_PROJECT_VERSION = 2; MARKETING_VERSION = 1.0.0; ARCHS = arm64; ENABLE_USER_SCRIPT_SANDBOXING = NO; ASSETCATALOG_COMPILER_APPICON_NAME = AppIcon;/' \
            -e '/\/\* Begin PBXBuildFile section \*\//a\
        C0DEBEEF0000000000000110 = {isa = PBXBuildFile; fileRef = C0DEBEEF0000000000000112; };\
        C0DEBEEF0000000000000111 = {isa = PBXBuildFile; fileRef = C0DEBEEF0000000000000113; };' \
            -e '/\/\* Begin PBXFileReference section \*\//a\
        C0DEBEEF0000000000000112 = {isa = PBXFileReference; lastKnownFileType = folder.assetcatalog; path = Assets.xcassets; sourceTree = "<group>"; };\
        C0DEBEEF0000000000000113 = {isa = PBXFileReference; lastKnownFileType = file.storyboard; path = LaunchScreen.storyboard; sourceTree = "<group>"; };' \
            -e '/C0DEBEEF0000000000000003 \/\* Info.plist \*\/,$/a\
                C0DEBEEF0000000000000112,\
                C0DEBEEF0000000000000113,' \
            -e '/C0DEBEEF0000000000000050 \/\* Sources \*\/,$/a\
                C0DEBEEF0000000000000114,' \
            -e '/\/\* Begin PBXSourcesBuildPhase section \*\//i\
        C0DEBEEF0000000000000114 = {isa = PBXResourcesBuildPhase; buildActionMask = 2147483647; files = (C0DEBEEF0000000000000110, C0DEBEEF0000000000000111); runOnlyForDeploymentPostprocessing = 0; };' \
            -e '/"-ObjC",/a\
                    "-framework", Photos, "-framework", PhotosUI, "-framework", ImageIO, "-framework", AVFoundation, "-framework", LocalAuthentication, "-framework", UserNotifications, "-framework", CoreMotion, "-framework", CoreLocation, "-framework", SystemConfiguration, "-lresolv",' \
            "$project" > "$project.helico"
        mv "$project.helico" "$project"
        mkdir -p build/ios/xcode/main.xcodeproj/xcshareddata/xcschemes bin
        cp build/native/ios/helico.xcscheme build/ios/xcode/main.xcodeproj/xcshareddata/xcschemes/
        ;;
    *) echo "Unsupported platform: $1" >&2; exit 1 ;;
esac
