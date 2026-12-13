//go:build ios

#import <Foundation/Foundation.h>
#import <QuartzCore/CADisplayLink.h>
#import <QuartzCore/CABase.h>
#import <dispatch/dispatch.h>
#include "_cgo_export.h"

void mygo_ios_after_current_frame(uintptr_t handle) {
    dispatch_async(dispatch_get_main_queue(), ^{
        mygo_ios_display_frame_done(handle);
    });
}

// The link and its timeout both finish on the main queue.
@interface MyGoPlayerDisplayFrame : NSObject {
    uintptr_t _handle;
    CFTimeInterval _requestedAt;
    CADisplayLink *_link;
}
- (void)start:(uintptr_t)handle requestedAt:(CFTimeInterval)requestedAt;
- (void)finish;
@end

@implementation MyGoPlayerDisplayFrame
- (void)start:(uintptr_t)handle requestedAt:(CFTimeInterval)requestedAt {
    _handle = handle;
    _requestedAt = requestedAt;
    _link = [CADisplayLink displayLinkWithTarget:self selector:@selector(tick:)];
    if (@available(iOS 15.0, *)) {
        _link.preferredFrameRateRange = CAFrameRateRangeMake(30, 120, 120);
    }
    [_link addToRunLoop:NSRunLoop.mainRunLoop forMode:NSRunLoopCommonModes];
}

- (void)tick:(CADisplayLink *)link {
    if (link.timestamp > _requestedAt) {
        [self finish];
    }
}

- (void)finish {
    if (!_handle) {
        return;
    }
    uintptr_t handle = _handle;
    _handle = 0;
    [_link invalidate];
    _link = nil;
    // MyGo's display link can be later in this refresh's callback list.
    mygo_ios_after_current_frame(handle);
}
@end

void mygo_ios_after_display_frame(uintptr_t handle) {
    CFTimeInterval requestedAt = CACurrentMediaTime();
    dispatch_time_t deadline = dispatch_time(DISPATCH_TIME_NOW, 20 * NSEC_PER_MSEC);
    dispatch_async(dispatch_get_main_queue(), ^{
        MyGoPlayerDisplayFrame *frame = [MyGoPlayerDisplayFrame new];
        [frame start:handle requestedAt:requestedAt];
        dispatch_after(deadline, dispatch_get_main_queue(), ^{
            [frame finish];
        });
    });
}
