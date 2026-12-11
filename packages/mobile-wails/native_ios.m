//go:build ios && cgo

#import <AVFoundation/AVFoundation.h>
#import <ImageIO/ImageIO.h>
#import <LocalAuthentication/LocalAuthentication.h>
#import <Photos/Photos.h>
#import <PhotosUI/PhotosUI.h>
#import <Security/Security.h>
#import <UIKit/UIKit.h>
#import <WebKit/WebKit.h>
#import <objc/message.h>
#import <objc/runtime.h>
#include <stdbool.h>

extern void helicoIOSResult(char *, char *);
extern void helicoIOSEvent(char *, char *);

static void reply(NSString *request, id value, NSString *error) {
    if (!request) return;
    NSDictionary *body = error ? @{@"error": error} : @{@"value": value ?: NSNull.null};
    NSData *data = [NSJSONSerialization dataWithJSONObject:body options:0 error:nil];
    NSString *json = [[NSString alloc] initWithData:data encoding:NSUTF8StringEncoding];
    if (json) helicoIOSResult((char *)request.UTF8String, (char *)json.UTF8String);
}

static void emit(NSString *name, NSString *data) {
    helicoIOSEvent((char *)name.UTF8String, (char *)data.UTF8String);
}

static UIWindow *mainWindow(void) {
    id<UIApplicationDelegate> delegate = UIApplication.sharedApplication.delegate;
    return [delegate respondsToSelector:@selector(window)] ? delegate.window : nil;
}

static UIViewController *presenter(void) {
    UIViewController *controller = mainWindow().rootViewController;
    while (controller.presentedViewController) controller = controller.presentedViewController;
    return controller;
}

static bool pairingURL(NSURL *url) {
    NSString *link = url.absoluteString;
    return link.length <= 16400 && [link hasPrefix:@"helico://pair?p="];
}

static void forwardLink(NSURL *url) {
    dispatch_async(dispatch_get_main_queue(), ^{ emit(@"link", url.absoluteString); });
}

static UIView *privacyCover;

static void registerLifecycle(void) {
    NSNotificationCenter *notifications = NSNotificationCenter.defaultCenter;
    [notifications addObserverForName:UIApplicationWillResignActiveNotification object:nil queue:nil usingBlock:^(NSNotification *notice) {
        UIWindow *window = mainWindow();
        if (!window || privacyCover) return;
        privacyCover = [[UIView alloc] initWithFrame:window.bounds];
        privacyCover.autoresizingMask = UIViewAutoresizingFlexibleWidth | UIViewAutoresizingFlexibleHeight;
        privacyCover.backgroundColor = UIColor.systemBackgroundColor;
        [window addSubview:privacyCover];
    }];
    [notifications addObserverForName:UIApplicationDidEnterBackgroundNotification object:nil queue:nil usingBlock:^(NSNotification *notice) {
        emit(@"background", @"");
    }];
    [notifications addObserverForName:UIApplicationDidBecomeActiveNotification object:nil queue:nil usingBlock:^(NSNotification *notice) {
        emit(@"foreground", @"");
        [privacyCover removeFromSuperview];
        privacyCover = nil;
    }];
}

static BOOL finishLaunch(id self, SEL command, UIApplication *application, NSDictionary *options) {
    struct objc_super parent = {self, class_getSuperclass(object_getClass(self))};
    BOOL (*launchParent)(struct objc_super *, SEL, UIApplication *, NSDictionary *) = (void *)objc_msgSendSuper;
    BOOL launched = launchParent(&parent, command, application, options);
    registerLifecycle();
    NSURL *startURL = options[UIApplicationLaunchOptionsURLKey];
    if (pairingURL(startURL)) forwardLink(startURL);
    return launched;
}

static BOOL openURL(id self, SEL command, UIApplication *application, NSURL *url, NSDictionary *options) {
    if (!pairingURL(url)) return NO;
    forwardLink(url);
    return YES;
}

static void (*wailsNavigation)(id, SEL, WKWebView *, WKNavigationAction *, void (^)(WKNavigationActionPolicy));

static void restrictNavigation(id controller, SEL command, WKWebView *view, WKNavigationAction *action, void (^decide)(WKNavigationActionPolicy)) {
    NSURL *target = action.request.URL;
    if ([target.scheme isEqualToString:@"wails"] && [target.host isEqualToString:@"localhost"]) {
        wailsNavigation(controller, command, view, action, decide);
        return;
    }
    if (action.navigationType == WKNavigationTypeLinkActivated &&
        ([target.scheme isEqualToString:@"https"] || [target.scheme isEqualToString:@"http"])) {
        [UIApplication.sharedApplication openURL:target options:@{} completionHandler:nil];
    }
    decide(WKNavigationActionPolicyCancel);
}

NSString *helico_ios_delegate(void) {
    Class wails = NSClassFromString(@"WailsAppDelegate");
    if (!wails) return @"WailsAppDelegate";
    Class app = objc_allocateClassPair(wails, "HelicoAppDelegate", 0);
    SEL start = @selector(application:didFinishLaunchingWithOptions:);
    class_addMethod(app, start, (IMP)finishLaunch, method_getTypeEncoding(class_getInstanceMethod(wails, start)));
    class_addMethod(app, @selector(application:openURL:options:), (IMP)openURL, "B@:@@@");
    objc_registerClassPair(app);
    Class view = NSClassFromString(@"WailsViewController");
    SEL navigation = @selector(webView:decidePolicyForNavigationAction:decisionHandler:);
    Method policy = class_getInstanceMethod(view, navigation);
    if (policy) wailsNavigation = (void *)method_setImplementation(policy, (IMP)restrictNavigation);
    return NSStringFromClass(app);
}

static NSString *protectedPath(void) {
    NSURL *support = [NSFileManager.defaultManager URLsForDirectory:NSApplicationSupportDirectory inDomains:NSUserDomainMask].firstObject;
    NSURL *folder = [support URLByAppendingPathComponent:@"HelicoMobile" isDirectory:YES];
    NSDictionary *attributes = @{NSFileProtectionKey: NSFileProtectionComplete};
    if (!folder || ![NSFileManager.defaultManager createDirectoryAtURL:folder withIntermediateDirectories:YES attributes:attributes error:nil]) return nil;
    if (![folder setResourceValue:@YES forKey:NSURLIsExcludedFromBackupKey error:nil]) return nil;
    return folder.path;
}

static NSDictionary *legacyStore(void) {
    NSMutableDictionary *state = [NSMutableDictionary dictionary];
    for (NSString *name in @[@"phone-key", @"computers", @"settings"]) {
        NSData *key = [name dataUsingEncoding:NSUTF8StringEncoding];
        for (NSString *service in @[@"app:no-auth", @"app"]) {
            NSDictionary *query = @{
                (__bridge id)kSecClass: (__bridge id)kSecClassGenericPassword,
                (__bridge id)kSecAttrService: service,
                (__bridge id)kSecAttrAccount: key,
                (__bridge id)kSecAttrGeneric: key,
                (__bridge id)kSecReturnData: @YES,
                (__bridge id)kSecMatchLimit: (__bridge id)kSecMatchLimitOne,
            };
            CFTypeRef result = NULL;
            OSStatus status = SecItemCopyMatching((__bridge CFDictionaryRef)query, &result);
            if (status == errSecItemNotFound) continue;
            NSData *value = CFBridgingRelease(result);
            NSString *decoded = value ? [[NSString alloc] initWithData:value encoding:NSUTF8StringEncoding] : nil;
            if (status != errSecSuccess || !decoded) {
                state[@"failed"] = @YES;
                if ([name isEqualToString:@"settings"]) state[name] = @"{\"lock\":true}";
            } else {
                state[[name isEqualToString:@"phone-key"] ? @"phoneKey" : name] = decoded;
            }
            break;
        }
    }
    return state;
}

static NSDictionary *smallImage(UIImage *photo) {
    if (!photo || photo.size.width <= 0 || photo.size.height <= 0) return nil;
    CGFloat ratio = MIN(1.0, 2048 / MAX(photo.size.width, photo.size.height));
    CGSize size = CGSizeMake(MAX(1, floor(photo.size.width * ratio)), MAX(1, floor(photo.size.height * ratio)));
    UIGraphicsImageRendererFormat *format = [UIGraphicsImageRendererFormat defaultFormat];
    format.scale = 1;
    UIGraphicsImageRenderer *renderer = [[UIGraphicsImageRenderer alloc] initWithSize:size format:format];
    NSData *jpeg = [renderer JPEGDataWithCompressionQuality:0.88 actions:^(UIGraphicsImageRendererContext *context) {
        [photo drawInRect:(CGRect){CGPointZero, size}];
    }];
    if (!jpeg.length || jpeg.length > 4 * 1024 * 1024) return nil;
    return @{@"name": @"helico-image.jpg", @"mimeType": @"image/jpeg", @"data": [jpeg base64EncodedStringWithOptions:0]};
}

@interface HelicoScanner : UIViewController <AVCaptureMetadataOutputObjectsDelegate>
@property(nonatomic, strong) AVCaptureSession *session;
@property(nonatomic, strong) AVCaptureVideoPreviewLayer *preview;
@property(nonatomic, strong) dispatch_queue_t captureQueue;
@property(nonatomic, copy) void (^completion)(NSString *, NSString *);
- (void)finish:(NSString *)link error:(NSString *)error;
@end

@implementation HelicoScanner
- (void)viewDidLoad {
    [super viewDidLoad];
    self.view.backgroundColor = UIColor.blackColor;
    self.session = [[AVCaptureSession alloc] init];
    self.captureQueue = dispatch_queue_create("helico.camera", DISPATCH_QUEUE_SERIAL);
    self.preview = [AVCaptureVideoPreviewLayer layerWithSession:self.session];
    self.preview.videoGravity = AVLayerVideoGravityResizeAspectFill;
    [self.view.layer addSublayer:self.preview];
    UIButton *close = [UIButton buttonWithType:UIButtonTypeClose];
    [close addTarget:self action:@selector(cancel) forControlEvents:UIControlEventTouchUpInside];
    close.translatesAutoresizingMaskIntoConstraints = NO;
    [self.view addSubview:close];
    [NSLayoutConstraint activateConstraints:@[
        [close.topAnchor constraintEqualToAnchor:self.view.safeAreaLayoutGuide.topAnchor constant:16],
        [close.trailingAnchor constraintEqualToAnchor:self.view.safeAreaLayoutGuide.trailingAnchor constant:-16],
    ]];
    dispatch_async(self.captureQueue, ^{
        AVCaptureDevice *device = [AVCaptureDevice defaultDeviceWithMediaType:AVMediaTypeVideo];
        NSError *error = nil;
        AVCaptureDeviceInput *input = device ? [AVCaptureDeviceInput deviceInputWithDevice:device error:&error] : nil;
        AVCaptureMetadataOutput *output = [[AVCaptureMetadataOutput alloc] init];
        if (!input || ![self.session canAddInput:input] || ![self.session canAddOutput:output]) {
            dispatch_async(dispatch_get_main_queue(), ^{ [self finish:nil error:@"Camera is unavailable"]; });
            return;
        }
        [self.session addInput:input];
        [self.session addOutput:output];
        if (![output.availableMetadataObjectTypes containsObject:AVMetadataObjectTypeQRCode]) {
            dispatch_async(dispatch_get_main_queue(), ^{ [self finish:nil error:@"QR scanning is unavailable"]; });
            return;
        }
        [output setMetadataObjectsDelegate:self queue:dispatch_get_main_queue()];
        output.metadataObjectTypes = @[AVMetadataObjectTypeQRCode];
        [self.session startRunning];
    });
}
- (void)viewDidLayoutSubviews {
    [super viewDidLayoutSubviews];
    self.preview.frame = self.view.bounds;
}
- (void)viewDidDisappear:(BOOL)animated {
    [super viewDidDisappear:animated];
    if (self.isBeingDismissed) [self finish:nil error:nil];
}
- (void)cancel { [self finish:nil error:nil]; }
- (void)finish:(NSString *)link error:(NSString *)error {
    if (!self.completion) return;
    void (^completion)(NSString *, NSString *) = self.completion;
    self.completion = nil;
    dispatch_async(self.captureQueue, ^{ [self.session stopRunning]; });
    [self dismissViewControllerAnimated:YES completion:^{ completion(link, error); }];
}
- (void)captureOutput:(AVCaptureOutput *)output didOutputMetadataObjects:(NSArray<__kindof AVMetadataObject *> *)objects fromConnection:(AVCaptureConnection *)connection {
    for (AVMetadataMachineReadableCodeObject *object in objects) {
        NSString *value = object.stringValue;
        if ([value hasPrefix:@"helico://pair?p="] && value.length <= 16400) {
            [self finish:value error:nil];
            return;
        }
    }
}
@end

@interface HelicoNative : NSObject <PHPickerViewControllerDelegate, UIImagePickerControllerDelegate, UINavigationControllerDelegate>
@property(nonatomic, copy) NSString *pending;
@property(nonatomic, strong) LAContext *authentication;
@property(nonatomic, weak) UIViewController *dialog;
- (void)perform:(NSString *)request command:(NSString *)command payload:(NSString *)payload;
@end

@implementation HelicoNative
- (void)finish:(NSString *)request value:(id)value error:(NSString *)error {
    if (![self.pending isEqualToString:request]) return;
    self.pending = nil;
    self.authentication = nil;
    self.dialog = nil;
    reply(request, value, error);
}
- (void)perform:(NSString *)request command:(NSString *)command payload:(NSString *)payload {
    if ([command isEqualToString:@"cancel"]) {
        if (![self.pending isEqualToString:request]) return;
        [self.authentication invalidate];
        if ([self.dialog isKindOfClass:HelicoScanner.class]) [(HelicoScanner *)self.dialog finish:nil error:nil];
        else [self.dialog dismissViewControllerAnimated:YES completion:nil];
        [self finish:request value:nil error:nil];
        return;
    }
    if (self.pending) { reply(request, nil, @"Another system dialog is open"); return; }
    self.pending = request;
    if ([command isEqualToString:@"authenticate"]) {
        LAContext *context = [[LAContext alloc] init];
        self.authentication = context;
        if (![context canEvaluatePolicy:LAPolicyDeviceOwnerAuthentication error:nil]) {
            [self finish:request value:nil error:@"Set up a device passcode to protect Helico"];
            return;
        }
        [context evaluatePolicy:LAPolicyDeviceOwnerAuthentication localizedReason:@"Unlock Helico" reply:^(BOOL ok, NSError *error) {
            dispatch_async(dispatch_get_main_queue(), ^{ [self finish:request value:@(ok) error:nil]; });
        }];
    } else if ([command isEqualToString:@"pick"]) {
        PHPickerConfiguration *configuration = [[PHPickerConfiguration alloc] init];
        configuration.filter = PHPickerFilter.imagesFilter;
        configuration.selectionLimit = 1;
        PHPickerViewController *picker = [[PHPickerViewController alloc] initWithConfiguration:configuration];
        picker.delegate = self;
        picker.modalPresentationStyle = UIModalPresentationFullScreen;
        [self present:picker forRequest:request];
    } else if ([command isEqualToString:@"scan"] || [command isEqualToString:@"photo"]) {
        BOOL scanner = [command isEqualToString:@"scan"];
        [AVCaptureDevice requestAccessForMediaType:AVMediaTypeVideo completionHandler:^(BOOL granted) {
            dispatch_async(dispatch_get_main_queue(), ^{
                if (![self.pending isEqualToString:request]) return;
                if (!granted) { [self finish:request value:nil error:@"Camera permission was not granted"]; return; }
                if (scanner) {
                    HelicoScanner *scan = [[HelicoScanner alloc] init];
                    scan.completion = ^(NSString *link, NSString *error) { [self finish:request value:link error:error]; };
                    scan.modalPresentationStyle = UIModalPresentationFullScreen;
                    [self present:scan forRequest:request];
                } else if ([UIImagePickerController isSourceTypeAvailable:UIImagePickerControllerSourceTypeCamera]) {
                    UIImagePickerController *camera = [[UIImagePickerController alloc] init];
                    camera.sourceType = UIImagePickerControllerSourceTypeCamera;
                    camera.delegate = self;
                    camera.modalPresentationStyle = UIModalPresentationFullScreen;
                    [self present:camera forRequest:request];
                } else {
                    [self finish:request value:nil error:@"Camera is unavailable"];
                }
            });
        }];
    } else if ([command isEqualToString:@"save"]) {
        NSDictionary *image = [NSJSONSerialization JSONObjectWithData:[payload dataUsingEncoding:NSUTF8StringEncoding] options:0 error:nil];
        NSData *data = [[NSData alloc] initWithBase64EncodedString:image[@"data"] options:0];
        NSString *filename = image[@"name"];
        [PHPhotoLibrary requestAuthorizationForAccessLevel:PHAccessLevelAddOnly handler:^(PHAuthorizationStatus status) {
            if (status != PHAuthorizationStatusAuthorized && status != PHAuthorizationStatusLimited) {
                dispatch_async(dispatch_get_main_queue(), ^{ [self finish:request value:nil error:@"Photo library permission was not granted"]; });
                return;
            }
            [PHPhotoLibrary.sharedPhotoLibrary performChanges:^{
                PHAssetCreationRequest *asset = [PHAssetCreationRequest creationRequestForAsset];
                PHAssetResourceCreationOptions *options = [[PHAssetResourceCreationOptions alloc] init];
                options.originalFilename = filename;
                [asset addResourceWithType:PHAssetResourceTypePhoto data:data options:options];
            } completionHandler:^(BOOL success, NSError *error) {
                dispatch_async(dispatch_get_main_queue(), ^{ [self finish:request value:nil error:success ? nil : @"Could not save the image"]; });
            }];
        }];
    } else {
        [self finish:request value:nil error:@"Unsupported system operation"];
    }
}
- (void)present:(UIViewController *)controller forRequest:(NSString *)request {
    UIViewController *parent = presenter();
    if (!parent.view.window || UIApplication.sharedApplication.applicationState != UIApplicationStateActive) {
        [self finish:request value:nil error:@"App is not active"];
        return;
    }
    self.dialog = controller;
    [parent presentViewController:controller animated:YES completion:nil];
}
- (void)picker:(PHPickerViewController *)picker didFinishPicking:(NSArray<PHPickerResult *> *)results {
    NSString *request = self.pending;
    [picker dismissViewControllerAnimated:YES completion:nil];
    NSItemProvider *provider = results.firstObject.itemProvider;
    if (!provider) { [self finish:request value:nil error:nil]; return; }
    if (![provider canLoadObjectOfClass:UIImage.class]) { [self finish:request value:nil error:@"Could not read the selected image"]; return; }
    [provider loadObjectOfClass:UIImage.class completionHandler:^(UIImage *photo, NSError *error) {
        NSDictionary *image = smallImage(photo);
        dispatch_async(dispatch_get_main_queue(), ^{ [self finish:request value:image error:image ? nil : @"Could not read the selected image"]; });
    }];
}
- (void)imagePickerControllerDidCancel:(UIImagePickerController *)picker {
    [picker dismissViewControllerAnimated:YES completion:nil];
    [self finish:self.pending value:nil error:nil];
}
- (void)imagePickerController:(UIImagePickerController *)picker didFinishPickingMediaWithInfo:(NSDictionary<UIImagePickerControllerInfoKey,id> *)info {
    NSString *request = self.pending;
    UIImage *photo = info[UIImagePickerControllerOriginalImage];
    [picker dismissViewControllerAnimated:YES completion:nil];
    dispatch_async(dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^{
        NSDictionary *image = smallImage(photo);
        dispatch_async(dispatch_get_main_queue(), ^{ [self finish:request value:image error:image ? nil : @"Could not read the camera image"]; });
    });
}
@end

bool helico_ios_call(const char *id, const char *action, const char *input) {
    @autoreleasepool {
        NSString *request = [NSString stringWithUTF8String:id];
        NSString *command = [NSString stringWithUTF8String:action];
        NSString *payload = [NSString stringWithUTF8String:input];
        if (!request || !command || !payload) return false;
        if ([command isEqualToString:@"storage"]) {
            NSString *directory = protectedPath();
            reply(request, directory, directory ? nil : @"Protected storage is unavailable");
        } else if ([command isEqualToString:@"legacy"]) {
            reply(request, legacyStore(), nil);
        } else {
            dispatch_async(dispatch_get_main_queue(), ^{
                static HelicoNative *native;
                if (!native) native = [[HelicoNative alloc] init];
                [native perform:request command:command payload:payload];
            });
        }
        return true;
    }
}
