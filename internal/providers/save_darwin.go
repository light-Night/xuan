//go:build darwin && cgo

package providers

/*
#cgo LDFLAGS: -framework CoreFoundation -framework Security
#include <stdbool.h>
#include <CoreFoundation/CoreFoundation.h>
#include <Security/Security.h>

static CFDictionaryRef dictionary(const void **fields, const void **values, CFIndex count) {
    return CFDictionaryCreate(NULL, fields, values, count,
        &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
}

// Use the same generic password in the login Keychain as the SwiftUI editor.
// Neither the key nor its encoding passes through a command line or environment.
static OSStatus saveKey(const UInt8 *service, CFIndex ns, const UInt8 *account, CFIndex na,
                        const UInt8 *key, CFIndex nk) {
    CFStringRef s = CFStringCreateWithBytes(NULL, service, ns, kCFStringEncodingUTF8, false);
    CFStringRef a = CFStringCreateWithBytes(NULL, account, na, kCFStringEncodingUTF8, false);
    CFDataRef data = CFDataCreate(NULL, key, nk);
    const void *fields[] = {kSecClass, kSecAttrService, kSecAttrAccount, kSecValueData};
    const void *values[] = {kSecClassGenericPassword, s, a, data};
    CFDictionaryRef query = dictionary(fields, values, 3);
    CFDictionaryRef change = dictionary(fields+3, values+3, 1);
    OSStatus status = SecItemUpdate(query, change);
    if (status == errSecItemNotFound) {
        CFDictionaryRef item = dictionary(fields, values, 4);
        status = SecItemAdd(item, NULL);
        CFRelease(item);
    }
    CFRelease(query);
    CFRelease(change);
    CFRelease(data);
    CFRelease(a);
    CFRelease(s);
    return status;
}
*/
import "C"
import "unsafe"

func SaveKey(account, key string) error {
	ptr := func(s string) *C.UInt8 { return (*C.UInt8)(unsafe.Pointer(unsafe.StringData(s))) }
	if C.saveKey(ptr(KeychainService), C.CFIndex(len(KeychainService)),
		ptr(account), C.CFIndex(len(account)), ptr(key), C.CFIndex(len(key))) != C.errSecSuccess {
		return ErrKeychain
	}
	return nil
}
