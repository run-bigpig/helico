#import <UIKit/UIKit.h>

extern NSString *helico_ios_delegate(void);

int main(int argc, char *argv[]) {
    @autoreleasepool {
        return UIApplicationMain(argc, argv, nil, helico_ios_delegate());
    }
}
