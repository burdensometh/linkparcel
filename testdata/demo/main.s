.section .text code 16
.global _start
.extern sum
.weakextern optional
_start:
lea r1, seed
load64 r0, r1
call sum
movi r1, result
store64 r1, r0
movi r2, optional
halt

.section .rodata rodata 8
seed:
.u64 30

.section .bss bss 8
.global result
result:
.zero 8
.size result 8
