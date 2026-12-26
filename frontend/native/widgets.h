#include <stdlib.h>
#include <string.h>

enum { Label, Heading, Button, Entry, Secret, Memo, Choice, Queue };
static int action, kinds[64];

#if defined(__APPLE__)
#include "cocoa.h"
#elif defined(_WIN32)
#include "win.h"
#else
#include "gtk.h"
#endif
#ifndef _WIN32
#include <time.h>
static void nw_wait(int ms) { struct timespec t={0,ms*1000000L}; nanosleep(&t,NULL); }
#endif
#ifndef JD2J_PROBE
static int nw_press(int id) { return 0; }
static int nw_scroll(int id,int end) { return 0; }
#endif
