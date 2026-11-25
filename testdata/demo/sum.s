.section .text code 16
.global sum
.extern bump
sum:
movi r3, 7
add r0, r3
call bump
ret
