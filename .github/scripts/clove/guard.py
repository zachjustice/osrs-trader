"""Run inside the worker. Block nested subvolumes with independent quotas."""
import ctypes as c
import errno
import os
import sys


class Comparison(c.Structure):
    _fields_ = [("arg", c.c_uint), ("op", c.c_int),
                ("mask", c.c_uint64), ("value", c.c_uint64)]


lib = c.CDLL("libseccomp.so.2")
lib.seccomp_init.restype = c.c_void_p
ctx = c.c_void_p(lib.seccomp_init(0x7fff0000))  # SCMP_ACT_ALLOW
# ioctl request type BTRFS_IOCTL_MAGIC, SCMP_CMP_MASKED_EQ.
rule = Comparison(1, 7, 0xff00, 0x9400)
ioctl = lib.seccomp_syscall_resolve_name(b"ioctl")
if (not ctx or ioctl < 0 or
        lib.seccomp_rule_add_array(ctx, 0x50000 | errno.EPERM, ioctl, 1, c.byref(rule))
        or lib.seccomp_load(ctx)):
    sys.exit("Cannot restrict Btrfs ioctls")
if sys.argv[1] == "--exec":
    os.execv(sys.argv[2], sys.argv[2:])
os.execv("/bin/bash", ["bash", "-euc", *sys.argv[1:]])
