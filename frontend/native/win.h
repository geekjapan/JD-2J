#define UNICODE
#define _UNICODE
#include <windows.h>
#include <stdint.h>

static HWND panel,widgets[64];
static HFONT regular,heading;
static int dpi;

static wchar_t *wide(const char *s) {
    int n=MultiByteToWideChar(CP_UTF8,MB_ERR_INVALID_CHARS,s,-1,NULL,0);
    if(!n) return NULL;
    wchar_t *w=malloc(n*sizeof(*w));
    if (w) MultiByteToWideChar(CP_UTF8,MB_ERR_INVALID_CHARS,s,-1,w,n);
    return w;
}
static int pixels(int n) { return MulDiv(n,dpi,96); }
static LRESULT CALLBACK dispatch(HWND w,UINT m,WPARAM wp,LPARAM lp) {
    if(m==WM_COMMAND && HIWORD(wp)==BN_CLICKED) {
        int id=LOWORD(wp);
        if(id>0 && id<64 && kinds[id]==Button && (HWND)lp==widgets[id]) action=id;
        return 0;
    }
    return DefWindowProcW(w,m,wp,lp);
}
static int nw_open(int w,int h) {
    SetProcessDPIAware();
    HINSTANCE instance=GetModuleHandleW(NULL);
    WNDCLASSW wc={0};
    wc.lpfnWndProc=dispatch;
    wc.hInstance=instance;
    wc.hCursor=LoadCursorW(NULL,IDC_ARROW);
    wc.hbrBackground=(HBRUSH)(COLOR_BTNFACE+1);
    wc.lpszClassName=L"JD2JNative";
    if(!RegisterClassW(&wc)) return 0;
    HDC dc=GetDC(NULL);
    dpi=GetDeviceCaps(dc,LOGPIXELSY);
    ReleaseDC(NULL,dc);
    RECT area;
    SystemParametersInfoW(SPI_GETWORKAREA,0,&area,0);
    int aw=area.right-area.left, ah=area.bottom-area.top;
    dpi=min(dpi,min(96*(aw-32)/w,96*(ah-64)/h));
    DWORD style=WS_CAPTION|WS_SYSMENU|WS_MINIMIZEBOX;
    RECT rect={0,0,pixels(w),pixels(h)};
    AdjustWindowRect(&rect,style,FALSE);
    int width=rect.right-rect.left,height=rect.bottom-rect.top;
    panel=CreateWindowW(wc.lpszClassName,L"JD-2J",style,
        area.left+(aw-width)/2,area.top+(ah-height)/2,width,height,NULL,NULL,instance,NULL);
    regular=CreateFontW(-pixels(15),0,0,0,FW_NORMAL,0,0,0,DEFAULT_CHARSET,0,0,CLEARTYPE_QUALITY,0,L"Yu Gothic UI");
    heading=CreateFontW(-pixels(19),0,0,0,FW_BOLD,0,0,0,DEFAULT_CHARSET,0,0,CLEARTYPE_QUALITY,0,L"Yu Gothic UI");
    return panel && regular && heading;
}
static int nw_add(int id,int kind,const char *s,int x,int y,int w,int h) {
    DWORD style=WS_CHILD|WS_VISIBLE, ex=0;
    LPCWSTR name=L"STATIC";
    kinds[id]=kind;
    wchar_t *title=wide(s);
    if(!title) return 0;
    LPCWSTR caption=title;
    if(kind!=Label && kind!=Heading) style|=WS_TABSTOP;
    if(kind==Button) {
        name=L"BUTTON"; style|=BS_PUSHBUTTON;
    } else if(kind==Entry || kind==Secret || kind==Memo) {
        name=L"EDIT"; ex=WS_EX_CLIENTEDGE;
        caption=L"";
        if(kind==Memo) style|=ES_MULTILINE|ES_READONLY|ES_AUTOVSCROLL|WS_VSCROLL;
        else {
            style|=ES_AUTOHSCROLL;
            if(kind==Secret) style|=ES_PASSWORD;
            y+=4; h-=8;
        }
    } else if(kind==Choice) {
        name=L"COMBOBOX"; style|=CBS_DROPDOWNLIST|WS_VSCROLL;
        y+=4; h+=210;
    } else if(kind==Queue) {
        name=L"LISTBOX"; ex=WS_EX_CLIENTEDGE; caption=L"";
        style|=LBS_NOINTEGRALHEIGHT|LBS_NOTIFY|WS_VSCROLL|WS_HSCROLL;
    } else style|=SS_CENTERIMAGE|SS_LEFTNOWORDWRAP|SS_NOPREFIX;
    HWND v=CreateWindowExW(ex,name,caption,style,pixels(x),pixels(y),pixels(w),pixels(h),
        panel,(HMENU)(INT_PTR)id,GetModuleHandleW(NULL),NULL);
    free(title);
    if(!v) return 0;
    widgets[id]=v;
    SendMessageW(v,WM_SETFONT,(WPARAM)(kind==Heading ? heading : regular),TRUE);
    if(kind==Entry || kind==Secret) SendMessageW(v,EM_SETMARGINS,EC_LEFTMARGIN|EC_RIGHTMARGIN,MAKELONG(5,5));
    if(kind==Queue) SendMessageW(v,LB_SETHORIZONTALEXTENT,pixels(1200),0);
    if(kind==Choice) SendMessageW(v,CB_SETDROPPEDWIDTH,pixels(330),0);
    return 1;
}
// Windows derives the name of an edit control from the label created before it. This window shows no placeholder.
static void nw_rename(int id,const char *s) {}
static int nw_show(void) {
    ShowWindow(panel,SW_SHOWNORMAL);
    UpdateWindow(panel);
    return IsWindowVisible(panel);
}
static int nw_poll(void) {
    MSG m;
    action=0;
    for(int i=0;i<32 && !action && PeekMessageW(&m,NULL,0,0,PM_REMOVE);i++){
        if(m.message==WM_QUIT) return -1;
        if(!IsDialogMessageW(panel,&m)) {TranslateMessage(&m); DispatchMessageW(&m);}
    }
    return IsWindow(panel) ? action : -1;
}
// Messages sent from another process, such as UI Automation queries, run only while this thread pumps. Wake for them at once.
static void nw_wait(int ms) { MsgWaitForMultipleObjectsEx(0,NULL,ms,QS_ALLINPUT,MWMO_INPUTAVAILABLE); }
static void nw_set(int id,const char *s) {
    wchar_t *text=wide(s);
    if (text) SetWindowTextW(widgets[id],text);
    free(text);
}
static char *nw_get(int id) {
    HWND window=widgets[id];
    int n=GetWindowTextLengthW(window);
    wchar_t *text=calloc(n+1,sizeof(*text));
    if(!text) return NULL;
    GetWindowTextW(window,text,n+1);
    int bytes=WideCharToMultiByte(CP_UTF8,WC_ERR_INVALID_CHARS,text,-1,NULL,0,NULL,NULL);
    char *s=bytes ? malloc(bytes) : NULL;
    if(s) WideCharToMultiByte(CP_UTF8,WC_ERR_INVALID_CHARS,text,-1,s,bytes,NULL,NULL);
    free(text);
    return s;
}
static void nw_enable(int id,int yes) { EnableWindow(widgets[id],yes); }
static void nw_clear(int id) {
    SendMessageW(widgets[id],kinds[id]==Queue ? LB_RESETCONTENT : CB_RESETCONTENT,0,0);
}
static void nw_append(int id,const char *s) {
    wchar_t *text=wide(s);
    if(text) SendMessageW(widgets[id],kinds[id]==Queue ? LB_ADDSTRING : CB_ADDSTRING,0,(LPARAM)text);
    free(text);
}
static void nw_select(int id,int at) {
    SendMessageW(widgets[id],kinds[id]==Queue ? LB_SETCURSEL : CB_SETCURSEL,at,0);
}
static int nw_selection(int id) {
    return (int)SendMessageW(widgets[id],kinds[id]==Queue ? LB_GETCURSEL : CB_GETCURSEL,0,0);
}
static void nw_update(int id,int at,const char *s) {
    HWND list=widgets[id];
    wchar_t *text=wide(s);
    if (!text) return;
    int first=SendMessageW(list,LB_GETTOPINDEX,0,0);
    int selected=nw_selection(id);
    if(SendMessageW(list,LB_INSERTSTRING,at,(LPARAM)text)>=0) {
        SendMessageW(list,LB_DELETESTRING,at+1,0);
        if (selected==at) nw_select(id,at);
        SendMessageW(list,LB_SETTOPINDEX,first,0);
    }
    free(text);
}
#ifdef JD2J_PROBE
static int nw_scroll(int id,int end) {
    if(end) SendMessageW(widgets[id],LB_SETTOPINDEX,SendMessageW(widgets[id],LB_GETCOUNT,0,0)-1,0);
    return (int)SendMessageW(widgets[id],LB_GETTOPINDEX,0,0);
}
static int nw_press(int id) {
    action=0;
    if(id<0) { SendMessageW(panel,WM_CLOSE,0,0); return IsWindow(panel) ? 0 : -1; }
    if(IsWindowEnabled(widgets[id])) SendMessageW(widgets[id],BM_CLICK,0,0);
    return action;
}
#endif
