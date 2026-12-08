.text
.globl _start
_start:
    bl   _init_libc
    bl   main
    bl   _exit
1:  b    1b
