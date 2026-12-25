#import <Cocoa/Cocoa.h>

static NSWindow *panel;
static NSView *widgets[64];
static NSMutableArray<NSString *> *rows;
@interface WindowEvents : NSObject <NSTableViewDataSource, NSTableViewDelegate>
@end
@implementation WindowEvents
- (void)activate:(NSButton *)button { action = (int)button.tag; }
- (NSInteger)numberOfRowsInTableView:(NSTableView *)table { return rows.count; }
- (NSView *)tableView:(NSTableView *)table viewForTableColumn:(NSTableColumn *)column row:(NSInteger)row {
    NSTextField *label = [NSTextField labelWithString:rows[row]];
    label.lineBreakMode = NSLineBreakByTruncatingMiddle;
    return label;
}
@end
static WindowEvents *events;

static int nw_open(int w, int h) {
    @autoreleasepool {
        [NSApplication sharedApplication];
        [NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];
        [NSApp finishLaunching];
        panel = [[NSWindow alloc] initWithContentRect:NSMakeRect(0,0,w,h)
            styleMask:NSWindowStyleMaskTitled|NSWindowStyleMaskClosable|NSWindowStyleMaskMiniaturizable
            backing:NSBackingStoreBuffered defer:NO];
        panel.title = @"JD-2J";
        panel.releasedWhenClosed = NO;
        events = [WindowEvents new];
        rows = [NSMutableArray array];
        NSMenu *menu = [NSMenu new];
        NSMenuItem *app = [menu addItemWithTitle:@"JD-2J" action:nil keyEquivalent:@""];
        app.submenu = [[NSMenu alloc] initWithTitle:@"JD-2J"];
        [app.submenu addItemWithTitle:@"JD-2J を終了" action:@selector(performClose:) keyEquivalent:@"q"];
        [app.submenu addItemWithTitle:@"ウインドウを閉じる" action:@selector(performClose:) keyEquivalent:@"w"];
        NSMenuItem *edit = [menu addItemWithTitle:@"編集" action:nil keyEquivalent:@""];
        edit.submenu = [[NSMenu alloc] initWithTitle:@"編集"];
        [edit.submenu addItemWithTitle:@"切り取り" action:@selector(cut:) keyEquivalent:@"x"];
        [edit.submenu addItemWithTitle:@"コピー" action:@selector(copy:) keyEquivalent:@"c"];
        [edit.submenu addItemWithTitle:@"ペースト" action:@selector(paste:) keyEquivalent:@"v"];
        [edit.submenu addItemWithTitle:@"すべて選択" action:@selector(selectAll:) keyEquivalent:@"a"];
        NSApp.mainMenu = menu;
        return panel != nil;
    }
}
static int nw_add(int key, int kind, const char *s, int x, int y, int w, int h) {
    @autoreleasepool {
        NSString *text = [NSString stringWithUTF8String:s];
        NSRect rect = NSMakeRect(x, panel.contentView.bounds.size.height-y-h, w, h);
        NSView *v;
        kinds[key] = kind;
        if (kind == Button) {
            NSButton *b = [NSButton buttonWithTitle:text target:events action:@selector(activate:)];
            b.tag = key;
            v = b;
        } else if (kind == Choice) {
            v = [[NSPopUpButton alloc] initWithFrame:rect pullsDown:NO];
        } else if (kind == Queue || kind == Memo) {
            NSScrollView *box = [[NSScrollView alloc] initWithFrame:rect];
            box.hasVerticalScroller = YES;
            box.borderType = NSBezelBorder;
            if (kind == Queue) {
                NSTableView *list = [[NSTableView alloc] initWithFrame:box.bounds];
                NSTableColumn *col = [[NSTableColumn alloc] initWithIdentifier:@"job"];
                col.width = w-24;
                [list addTableColumn:col];
                list.headerView = nil;
                list.rowHeight = 29;
                list.usesAlternatingRowBackgroundColors = YES;
                list.delegate = events;
                list.dataSource = events;
                v = list;
            } else {
                NSTextView *memo = [[NSTextView alloc] initWithFrame:box.bounds];
                memo.editable = NO;
                memo.richText = NO;
                // Read-only text needs no checking. Leaving it on keeps about 7 MB resident.
                memo.enabledTextCheckingTypes = 0;
                memo.font = [NSFont systemFontOfSize:13];
                memo.textContainerInset = NSMakeSize(6,5);
                memo.autoresizingMask = NSViewWidthSizable;
                v = memo;
            }
            box.documentView = v;
            [panel.contentView addSubview:box];
        } else if (kind == Entry || kind == Secret) {
            NSTextField *e = kind == Secret ? [NSSecureTextField new] : [NSTextField new];
            e.placeholderString = text;
            e.usesSingleLineMode = YES;
            rect.origin.y += (h-24)/2;
            rect.size.height = 24;
            v = e;
        } else {
            NSTextField *l = [NSTextField labelWithString:text];
            l.lineBreakMode = NSLineBreakByTruncatingTail;
            if (kind == Heading) l.font = [NSFont boldSystemFontOfSize:17];
            else l.textColor = NSColor.secondaryLabelColor;
            rect.origin.y -= (h-(kind==Heading ? 23:18))/2;
            v = l;
        }
        [v setAccessibilityLabel:text];
        widgets[key] = v;
        if (kind!=Queue && kind!=Memo) {
            v.frame = rect;
            [panel.contentView addSubview:v];
        }
        return v!=nil;
    }
}
static void nw_rename(int key,const char *s) {
    @autoreleasepool {
        NSTextField *e = (NSTextField *)widgets[key];
        [e setAccessibilityHelp:e.placeholderString];
        [e setAccessibilityLabel:[NSString stringWithUTF8String:s]];
    }
}
static int nw_show(void) {
    @autoreleasepool {
        [panel center];
        [panel makeKeyAndOrderFront:nil];
        [panel displayIfNeeded];
        [panel recalculateKeyViewLoop];
        return panel.isVisible;
    }
}
static int nw_poll(void) {
    @autoreleasepool {
        action = 0;
        for (int i=0;i<32 && !action;i++) {
            NSEvent *e = [NSApp nextEventMatchingMask:NSEventMaskAny untilDate:nil
                inMode:NSDefaultRunLoopMode dequeue:YES];
            if (!e) break;
            [NSApp sendEvent:e];
        }
        [NSApp updateWindows];
        return (panel.isVisible || panel.isMiniaturized || NSApp.isHidden) ? action : -1;
    }
}
static void nw_set(int key, const char *s) {
    @autoreleasepool {
        NSString *text = [NSString stringWithUTF8String:s];
        if (kinds[key]==Button) {
            [(NSButton *)widgets[key] setTitle:text];
            [widgets[key] setAccessibilityLabel:text];
        } else if (kinds[key]==Memo) [(NSTextView *)widgets[key] setString:text];
        else [(NSTextField *)widgets[key] setStringValue:text];
    }
}
static char *nw_get(int key) {
    @autoreleasepool {
        NSString *s = kinds[key]==Memo ? [(NSTextView *)widgets[key] string] : [(NSTextField *)widgets[key] stringValue];
        return strdup(s.UTF8String);
    }
}
static void nw_enable(int key, int yes) { @autoreleasepool { [(NSControl *)widgets[key] setEnabled:yes]; } }
static void nw_clear(int key) {
    @autoreleasepool {
        if (kinds[key]==Queue) [rows removeAllObjects];
        else [(NSPopUpButton *)widgets[key] removeAllItems];
    }
}
static void nw_append(int key,const char *s) {
    @autoreleasepool {
        NSString *text=[NSString stringWithUTF8String:s];
        if (kinds[key]==Queue) [rows addObject:text];
        else [(NSPopUpButton *)widgets[key] addItemWithTitle:text];
    }
}
static void nw_select(int key,int at) {
    @autoreleasepool {
        if (kinds[key]==Queue) {
            NSTableView *list=(NSTableView *)widgets[key];
            [list reloadData];
            if (at<0) [list deselectAll:nil];
            else {
                [list selectRowIndexes:[NSIndexSet indexSetWithIndex:at] byExtendingSelection:NO];
                [list scrollRowToVisible:at];
            }
        } else [(NSPopUpButton *)widgets[key] selectItemAtIndex:at];
    }
}
static int nw_selection(int key) {
    @autoreleasepool {
        return kinds[key]==Queue ? (int)[(NSTableView *)widgets[key] selectedRow]
                                 : (int)[(NSPopUpButton *)widgets[key] indexOfSelectedItem];
    }
}
static void nw_update(int key,int at,const char *s) {
    @autoreleasepool {
        rows[at]=[NSString stringWithUTF8String:s];
        [(NSTableView *)widgets[key] reloadDataForRowIndexes:[NSIndexSet indexSetWithIndex:at]
            columnIndexes:[NSIndexSet indexSetWithIndex:0]];
    }
}
#ifdef JD2J_PROBE
static int nw_scroll(int key,int end) {
    @autoreleasepool {
        NSTableView *v=(NSTableView *)widgets[key];
        if(end && rows.count) [v scrollRowToVisible:rows.count-1];
        return (int)v.visibleRect.origin.y;
    }
}
static int nw_press(int key) {
    @autoreleasepool {
        action=0;
        if (key<0) { [panel performClose:nil]; return panel.isVisible ? 0 : -1; }
        if ([(NSButton *)widgets[key] isEnabled]) [(NSButton *)widgets[key] performClick:nil];
        return action;
    }
}
#endif
