/* Linux pseudo-terminals do not implement modem-control ioctls.  SMSATBOX's
 * System.IO.Ports sets DTR/RTS on open.  Pretend they are set on PTYs only;
 * the real serial port is owned by smsatbox-serial-bridge.py. */
#define _GNU_SOURCE
#include <dlfcn.h>
#include <errno.h>
#include <stdarg.h>
#include <sys/ioctl.h>
#include <unistd.h>

int ioctl(int fd, unsigned long request, ...)
{
    static int (*real_ioctl)(int, unsigned long, ...);
    va_list ap;
    void *arg;
    int saved_errno;
    int ret;
    if (!real_ioctl) real_ioctl = dlsym(RTLD_NEXT, "ioctl");
    va_start(ap, request);
    arg = va_arg(ap, void *);
    va_end(ap);
    ret = real_ioctl(fd, request, arg);
    saved_errno = errno;
    if (ret == -1 && saved_errno == ENOTTY && isatty(fd)) {
        if (request == TIOCMGET && arg) {
            *(int *)arg = TIOCM_DTR | TIOCM_RTS;
            return 0;
        }
        if (request == TIOCMSET || request == TIOCMBIS || request == TIOCMBIC)
            return 0;
    }
    errno = saved_errno;
    return ret;
}
