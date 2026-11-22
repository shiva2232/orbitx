//go:build android && arm

package main

/*
#include <errno.h>
#include <limits.h>
#include <signal.h>
#include <string.h>

int sigemptyset(sigset_t *set) {
	if (set == NULL) {
		errno = EFAULT;
		return -1;
	}
	memset(set, 0, sizeof(*set));
	return 0;
}

int sigaddset(sigset_t *set, int signal_number) {
	if (set == NULL) {
		errno = EFAULT;
		return -1;
	}
	if (signal_number <= 0 || (unsigned int)signal_number > sizeof(*set) * CHAR_BIT) {
		errno = EINVAL;
		return -1;
	}
	*set |= 1UL << (signal_number - 1);
	return 0;
}

int sigfillset(sigset_t *set) {
	if (set == NULL) {
		errno = EFAULT;
		return -1;
	}
	*set = ~(sigset_t)0;
	return 0;
}
*/
import "C"
