package com.wails.app;

import android.app.Activity;
import android.app.KeyguardManager;
import android.content.ContentValues;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.content.pm.ResolveInfo;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.net.Uri;
import android.os.Build;
import android.provider.MediaStore;
import android.provider.Settings;
import android.util.Base64;
import android.view.WindowManager;
import android.webkit.WebResourceRequest;

import androidx.activity.OnBackPressedCallback;
import androidx.activity.result.ActivityResultLauncher;
import androidx.activity.result.contract.ActivityResultContracts;
import androidx.biometric.BiometricManager;
import androidx.biometric.BiometricPrompt;
import androidx.core.content.ContextCompat;
import androidx.core.content.FileProvider;
import androidx.lifecycle.DefaultLifecycleObserver;
import androidx.lifecycle.Lifecycle;
import androidx.lifecycle.LifecycleOwner;

import com.journeyapps.barcodescanner.ScanContract;
import com.journeyapps.barcodescanner.ScanOptions;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.InputStream;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;
import java.security.KeyStore;
import java.util.Arrays;
import java.util.List;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

import javax.crypto.Cipher;
import javax.crypto.spec.GCMParameterSpec;

public final class HelicoNative {
    private static final int MAX_IMAGE = 4 * 1024 * 1024;

    static { System.loadLibrary("wails"); }

    private native void attach();
    private native void detach();
    private static native void result(byte[] id, byte[] response);
    private static native void event(byte[] name, byte[] data);

    private final MainActivity activity;
    private final ExecutorService worker = Executors.newSingleThreadExecutor();
    private final ActivityResultLauncher<ScanOptions> scanner;
    private final ActivityResultLauncher<String> picker;
    private final ActivityResultLauncher<Uri> camera;
    private final ActivityResultLauncher<Intent> credential;
    private final ActivityResultLauncher<String> cameraPermission;
    private final ActivityResultLauncher<String> exportPicker;
    private String pending;
    private boolean installingUpdate;
    private BiometricPrompt biometric;
    private File capture;
    private JSONObject exportImage;

    // JNI holds the bridge for the lifetime of the Go process. Reuse it when
    // Android replaces the Activity so its callbacks target the new WebView.
    static WailsBridge bridgeFor(MainActivity activity) {
        Object retained = activity.getLastCustomNonConfigurationInstance();
        if (retained instanceof WailsBridge) {
            WailsBridge bridge = (WailsBridge) retained;
            bridge.attachActivity(activity);
            return bridge;
        }
        return new WailsBridge(activity);
    }

    HelicoNative(MainActivity activity) {
        this.activity = activity;
        activity.getWindow().addFlags(WindowManager.LayoutParams.FLAG_SECURE);
        scanner = activity.registerForActivityResult(new ScanContract(), scan -> finish(scan.getContents(), null));
        picker = activity.registerForActivityResult(new ActivityResultContracts.GetContent(), uri -> {
            final String id = takePending();
            if (id == null) return;
            if (uri == null) { complete(id, null, null); return; }
            worker.execute(() -> {
                try (InputStream source = activity.getContentResolver().openInputStream(uri)) {
                    complete(id, image(source), null);
                } catch (Exception error) {
                    complete(id, null, "Could not read the selected image");
                }
            });
        });
        camera = activity.registerForActivityResult(new ActivityResultContracts.TakePicture(), taken -> {
            final String id = takePending();
            final File file = capture;
            capture = null;
            if (file == null) { complete(id, null, "Could not read the camera image"); return; }
            if (!taken || id == null) { file.delete(); complete(id, null, null); return; }
            worker.execute(() -> {
                try (InputStream source = new FileInputStream(file)) {
                    complete(id, image(source), null);
                } catch (Exception error) {
                    complete(id, null, "Could not read the camera image");
                } finally {
                    file.delete();
                }
            });
        });
        credential = activity.registerForActivityResult(new ActivityResultContracts.StartActivityForResult(),
                answer -> finish(answer.getResultCode() == Activity.RESULT_OK, null));
        cameraPermission = activity.registerForActivityResult(new ActivityResultContracts.RequestPermission(), allowed -> {
            if (pending == null) return;
            if (allowed) openCamera();
            else finish(null, "Camera permission was not granted");
        });
        exportPicker = activity.registerForActivityResult(new ActivityResultContracts.CreateDocument("image/*"), uri -> {
            final String id = takePending();
            final JSONObject image = exportImage;
            exportImage = null;
            if (id == null || image == null) return;
            if (uri == null) { complete(id, null, null); return; }
            worker.execute(() -> writeImage(id, image, uri, false));
        });
        activity.addOnNewIntentListener(this::acceptLink);
        activity.getLifecycle().addObserver(new DefaultLifecycleObserver() {
            @Override public void onStart(LifecycleOwner owner) { sendEvent("foreground", ""); }
            @Override public void onPause(LifecycleOwner owner) {
                if (installingUpdate) finish(null, "Helico is no longer in the foreground");
            }
            @Override public void onStop(LifecycleOwner owner) {
                if (pending == null) sendEvent("background", "");
            }
            @Override public void onDestroy(LifecycleOwner owner) {
                finish(null, "Activity closed");
                worker.shutdown();
                detach();
            }
        });
        activity.getOnBackPressedDispatcher().addCallback(activity, new OnBackPressedCallback(true) {
            @Override public void handleOnBackPressed() { sendEvent("back", ""); }
        });
        attach();
        acceptLink(activity.getIntent());
    }

    public void dispatch(String id, String command, byte[] payload) {
        if (command.equals("storage")) {
            complete(id, new File(activity.getNoBackupFilesDir(), "helico").getAbsolutePath(), null);
            return;
        }
        if (command.equals("legacy")) {
            worker.execute(() -> complete(id, legacy(), null));
            return;
        }
        if (command.equals("updateInfo")) {
            try {
                PackageInfo installed = activity.getPackageManager().getPackageInfo(activity.getPackageName(), 0);
                JSONObject info = new JSONObject().put("version", installed.versionName)
                        .put("abis", new JSONArray(Arrays.asList(Build.SUPPORTED_ABIS)))
                        .put("cacheDir", activity.getCacheDir().getAbsolutePath());
                complete(id, info, null);
            } catch (Exception error) {
                complete(id, null, "Could not read the installed Helico version");
            }
            return;
        }
        activity.runOnUiThread(() -> {
            if (command.equals("cancel")) {
                if (id.equals(pending) && biometric != null) biometric.cancelAuthentication();
                if (id.equals(pending) && installingUpdate) finish(null, "Installation request cancelled");
                return;
            }
            if (pending != null) { complete(id, null, "Another system dialog is open"); return; }
            pending = id;
            try {
                switch (command) {
                    case "authenticate": authenticate(); break;
                    case "scan":
                        scanner.launch(new ScanOptions().setDesiredBarcodeFormats(ScanOptions.QR_CODE)
                                .setBeepEnabled(false).setOrientationLocked(false).setPrompt("Helico QR"));
                        break;
                    case "pick": picker.launch("image/*"); break;
                    case "photo":
                        if (ContextCompat.checkSelfPermission(activity, android.Manifest.permission.CAMERA)
                                == android.content.pm.PackageManager.PERMISSION_GRANTED) openCamera();
                        else cameraPermission.launch(android.Manifest.permission.CAMERA);
                        break;
                    case "save": save(new JSONObject(new String(payload, StandardCharsets.UTF_8))); break;
                    case "installUpdate":
                        installUpdate(id, new JSONObject(new String(payload, StandardCharsets.UTF_8)));
                        break;
                    default: finish(null, "Unsupported system operation");
                }
            } catch (Exception error) {
                finish(null, "Could not start the system operation");
            }
        });
    }

    private void installUpdate(String id, JSONObject update) throws Exception {
        String expectedVersion = update.getString("version");
        String checksum = update.getString("sha256");
        if (!checksum.matches("[a-f0-9]{64}")) throw new IllegalArgumentException();
        installingUpdate = true;
        File apk = new File(activity.getCacheDir(), "helico-updates/" + checksum + ".apk");
        PackageManager packages = activity.getPackageManager();
        worker.execute(() -> {
            boolean valid = false;
            try {
                PackageInfo installed = packages.getPackageInfo(activity.getPackageName(), 0);
                PackageInfo archive = packages.getPackageArchiveInfo(apk.getAbsolutePath(), 0);
                valid = archive != null && installed.packageName.equals(archive.packageName)
                        && expectedVersion.equals(archive.versionName) && versionCode(archive) > versionCode(installed);
            } catch (Exception ignored) { }
            boolean matches = valid;
            activity.runOnUiThread(() -> {
                if (!id.equals(pending)) return;
                if (!activity.getLifecycle().getCurrentState().isAtLeast(Lifecycle.State.RESUMED)) {
                    finish(null, "Helico is no longer in the foreground");
                    return;
                }
                if (!matches) { finish("incompatible", null); return; }
                try {
                    if (Build.VERSION.SDK_INT >= 26 && !packages.canRequestPackageInstalls()) {
                        activity.startActivity(new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                                Uri.fromParts("package", activity.getPackageName(), null)));
                        finish("permission-required", null);
                        return;
                    }
                    Uri content = FileProvider.getUriForFile(activity, activity.getPackageName() + ".fileprovider", apk);
                    Intent install = new Intent(Intent.ACTION_INSTALL_PACKAGE)
                            .setDataAndType(content, "application/vnd.android.package-archive")
                            .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION);
                    List<ResolveInfo> installers = packages.queryIntentActivities(install,
                            PackageManager.MATCH_DEFAULT_ONLY | PackageManager.MATCH_SYSTEM_ONLY);
                    if (installers.isEmpty()) { finish(null, "Android package installer unavailable"); return; }
                    ResolveInfo installer = installers.get(0);
                    install.setClassName(installer.activityInfo.packageName, installer.activityInfo.name);
                    activity.startActivity(install);
                    finish("installer-opened", null);
                } catch (Exception error) {
                    finish(null, "Could not open Android package installer");
                }
            });
        });
    }

    private static long versionCode(PackageInfo info) {
        return Build.VERSION.SDK_INT >= 28 ? info.getLongVersionCode() : info.versionCode;
    }

    static boolean restrictNavigation(MainActivity activity, WebResourceRequest request) {
        Uri address = request.getUrl();
        String scheme = address.getScheme();
        if ("https".equals(scheme) && "wails.localhost".equals(address.getAuthority())) return false;
        if (request.isForMainFrame() && request.hasGesture() && ("https".equals(scheme) || "http".equals(scheme))) {
            try { activity.startActivity(new Intent(Intent.ACTION_VIEW, address)); }
            catch (android.content.ActivityNotFoundException ignored) { }
        }
        return true;
    }

    private void authenticate() {
        if (Build.VERSION.SDK_INT < 30) {
            KeyguardManager keyguard = activity.getSystemService(KeyguardManager.class);
            Intent confirmation = keyguard.createConfirmDeviceCredentialIntent("Helico", null);
            if (confirmation == null) finish(null, "Set up a device screen lock to protect Helico");
            else credential.launch(confirmation);
            return;
        }
        int authenticators = BiometricManager.Authenticators.BIOMETRIC_STRONG | BiometricManager.Authenticators.DEVICE_CREDENTIAL;
        if (BiometricManager.from(activity).canAuthenticate(authenticators) != BiometricManager.BIOMETRIC_SUCCESS) {
            finish(null, "Set up a device screen lock to protect Helico");
            return;
        }
        biometric = new BiometricPrompt(activity, ContextCompat.getMainExecutor(activity), new BiometricPrompt.AuthenticationCallback() {
            @Override public void onAuthenticationSucceeded(BiometricPrompt.AuthenticationResult result) { finish(true, null); }
            @Override public void onAuthenticationError(int code, CharSequence message) { finish(false, null); }
        });
        biometric.authenticate(new BiometricPrompt.PromptInfo.Builder().setTitle("Helico")
                .setAllowedAuthenticators(authenticators).build());
    }

    private void openCamera() {
        try {
            File folder = new File(activity.getCacheDir(), "captures");
            if (!folder.isDirectory() && !folder.mkdirs()) throw new IllegalStateException();
            capture = File.createTempFile("helico-", ".jpg", folder);
            camera.launch(FileProvider.getUriForFile(activity, activity.getPackageName() + ".fileprovider", capture));
        } catch (Exception error) {
            if (capture != null) capture.delete();
            capture = null;
            finish(null, "Camera is unavailable");
        }
    }

    private JSONObject image(InputStream source) throws Exception {
        if (source == null) throw new IllegalArgumentException();
        ByteArrayOutputStream input = new ByteArrayOutputStream();
        byte[] buffer = new byte[32768];
        int count;
        while ((count = source.read(buffer)) != -1) {
            if (input.size() + count > 32 * 1024 * 1024) throw new IllegalArgumentException();
            input.write(buffer, 0, count);
        }
        byte[] data = input.toByteArray();
        BitmapFactory.Options options = new BitmapFactory.Options();
        options.inJustDecodeBounds = true;
        BitmapFactory.decodeByteArray(data, 0, data.length, options);
        if (options.outWidth <= 0 || options.outHeight <= 0) throw new IllegalArgumentException();
        options.inSampleSize = 1;
        while (Math.max(options.outWidth, options.outHeight) / options.inSampleSize > 2048) options.inSampleSize *= 2;
        options.inJustDecodeBounds = false;
        Bitmap bitmap = BitmapFactory.decodeByteArray(data, 0, data.length, options);
        if (bitmap == null) throw new IllegalArgumentException();
        ByteArrayOutputStream jpeg = new ByteArrayOutputStream();
        try {
            if (!bitmap.compress(Bitmap.CompressFormat.JPEG, 88, jpeg) || jpeg.size() > MAX_IMAGE) throw new IllegalArgumentException();
        } finally {
            bitmap.recycle();
        }
        return new JSONObject().put("name", "helico-image.jpg").put("mimeType", "image/jpeg")
                .put("data", Base64.encodeToString(jpeg.toByteArray(), Base64.NO_WRAP));
    }

    private void save(JSONObject image) {
        if (Build.VERSION.SDK_INT < 29) {
            exportImage = image;
            exportPicker.launch(image.optString("name"));
            return;
        }
        final String id = takePending();
        worker.execute(() -> {
            ContentValues values = new ContentValues();
            values.put(MediaStore.Images.Media.DISPLAY_NAME, image.optString("name"));
            values.put(MediaStore.Images.Media.MIME_TYPE, image.optString("mimeType"));
            values.put(MediaStore.Images.Media.RELATIVE_PATH, "Pictures/Helico");
            values.put(MediaStore.Images.Media.IS_PENDING, 1);
            Uri uri = null;
            try {
                uri = activity.getContentResolver().insert(MediaStore.Images.Media.EXTERNAL_CONTENT_URI, values);
                if (uri == null) throw new IllegalStateException();
            } catch (Exception error) {
                complete(id, null, "Could not save the image");
                return;
            }
            writeImage(id, image, uri, true);
        });
    }

    private void writeImage(String id, JSONObject image, Uri uri, boolean mediaStore) {
        try {
            try (OutputStream destination = activity.getContentResolver().openOutputStream(uri, "w")) {
                if (destination == null) throw new IllegalStateException();
                destination.write(Base64.decode(image.getString("data"), Base64.DEFAULT));
            }
            if (mediaStore) {
                ContentValues published = new ContentValues();
                published.put(MediaStore.Images.Media.IS_PENDING, 0);
                if (activity.getContentResolver().update(uri, published, null, null) != 1) throw new IllegalStateException();
            }
            complete(id, null, null);
        } catch (Exception error) {
            if (mediaStore) {
                try { activity.getContentResolver().delete(uri, null, null); } catch (Exception ignored) { }
            }
            complete(id, null, "Could not save the image");
        }
    }

    private JSONObject legacy() {
        SharedPreferences prefs = activity.getSharedPreferences("SecureStore", Activity.MODE_PRIVATE);
        JSONObject output = new JSONObject();
        boolean failed = false;
        for (String name : new String[]{"phone-key", "computers", "settings"}) {
            try {
                String record = prefs.getString("key_v1-" + name, null);
                if (record == null) record = prefs.getString(name, null);
                if (record == null) continue;
                String value = decryptLegacy(new JSONObject(record));
                output.put(name.equals("phone-key") ? "phoneKey" : name, value);
            } catch (Exception error) {
                failed = true;
                if (name.equals("settings")) put(output, "settings", "{\"lock\":true}");
            }
        }
        put(output, "failed", failed);
        return output;
    }

    private String decryptLegacy(JSONObject item) throws Exception {
        if (!item.optString("scheme").equals("aes")) throw new IllegalArgumentException();
        KeyStore keystore = KeyStore.getInstance("AndroidKeyStore");
        keystore.load(null);
        String alias = "AES/GCM/NoPadding:key_v1";
        if (item.optBoolean("usesKeystoreSuffix")) alias += ":keystoreUnauthenticated";
        if (!keystore.containsAlias(alias)) throw new IllegalArgumentException();
        KeyStore.SecretKeyEntry key = (KeyStore.SecretKeyEntry) keystore.getEntry(alias, null);
        Cipher cipher = Cipher.getInstance("AES/GCM/NoPadding");
        cipher.init(Cipher.DECRYPT_MODE, key.getSecretKey(), new GCMParameterSpec(item.getInt("tlen"),
                Base64.decode(item.getString("iv"), Base64.DEFAULT)));
        return new String(cipher.doFinal(Base64.decode(item.getString("ct"), Base64.DEFAULT)), StandardCharsets.UTF_8);
    }

    private void acceptLink(Intent intent) {
        if (intent == null || !Intent.ACTION_VIEW.equals(intent.getAction())) return;
        String link = intent.getDataString();
        if (link != null && link.startsWith("helico://pair?p=") && link.length() <= 16400) sendEvent("link", link);
    }

    private static void sendEvent(String name, String data) {
        event(name.getBytes(StandardCharsets.UTF_8), data.getBytes(StandardCharsets.UTF_8));
    }

    private String takePending() {
        String id = pending;
        pending = null;
        biometric = null;
        installingUpdate = false;
        return id;
    }

    private void finish(Object value, String error) { complete(takePending(), value, error); }

    private static void put(JSONObject output, String key, Object value) {
        try { output.put(key, value); } catch (Exception ignored) { }
    }

    private static void complete(String id, Object value, String error) {
        if (id == null) return;
        JSONObject response = new JSONObject();
        put(response, "value", value == null ? JSONObject.NULL : value);
        if (error != null) put(response, "error", error);
        result(id.getBytes(StandardCharsets.UTF_8), response.toString().getBytes(StandardCharsets.UTF_8));
    }
}
