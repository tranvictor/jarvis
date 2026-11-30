//go:build darwin

package ledgereum

/*
#cgo LDFLAGS: -framework CoreFoundation -framework IOKit
#include <stdlib.h>
#include <string.h>
#include <stdio.h>
#include <pthread.h>
#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/hid/IOHIDManager.h>
#include <mach/mach_error.h>

struct ledger_barrier {
	pthread_mutex_t mutex;
	pthread_cond_t cond;
	int count;
	int waiting;
	int generation;
};

static void ledger_barrier_init(struct ledger_barrier *b, int count) {
	pthread_mutex_init(&b->mutex, NULL);
	pthread_cond_init(&b->cond, NULL);
	b->count = count;
	b->waiting = 0;
	b->generation = 0;
}

static void ledger_barrier_wait(struct ledger_barrier *b) {
	int gen;

	pthread_mutex_lock(&b->mutex);
	gen = b->generation;
	b->waiting++;
	if (b->waiting >= b->count) {
		b->waiting = 0;
		b->generation++;
		pthread_cond_broadcast(&b->cond);
	} else {
		while (gen == b->generation)
			pthread_cond_wait(&b->cond, &b->mutex);
	}
	pthread_mutex_unlock(&b->mutex);
}

static void ledger_barrier_destroy(struct ledger_barrier *b) {
	pthread_mutex_destroy(&b->mutex);
	pthread_cond_destroy(&b->cond);
}

struct ledger_report {
	uint8_t *data;
	size_t len;
	struct ledger_report *next;
};

struct ledger_hid {
	IOHIDManagerRef mgr;
	IOHIDDeviceRef handle;
	CFRunLoopRef run_loop;
	CFRunLoopRef enumerate_loop;
	CFStringRef run_loop_mode;
	CFRunLoopSourceRef source;
	uint8_t *input_buf;
	CFIndex max_input;
	pthread_t thread;
	pthread_mutex_t mutex;
	pthread_cond_t cond;
	struct ledger_barrier barrier;
	struct ledger_barrier shutdown_barrier;
	int thread_started;
	int shutdown;
	int disconnected;
	struct ledger_report *reports;
	char err[256];
};

static int32_t ledger_int_prop(IOHIDDeviceRef device, CFStringRef key) {
	CFTypeRef ref = IOHIDDeviceGetProperty(device, key);
	if (ref && CFGetTypeID(ref) == CFNumberGetTypeID()) {
		int32_t value = 0;
		CFNumberGetValue((CFNumberRef)ref, kCFNumberSInt32Type, &value);
		return value;
	}
	return 0;
}

static void ledger_set_err(struct ledger_hid *dev, const char *msg) {
	snprintf(dev->err, sizeof(dev->err), "%s", msg);
}

static void ledger_set_io_err(struct ledger_hid *dev, const char *what, IOReturn ret) {
	snprintf(dev->err, sizeof(dev->err), "%s: (0x%08X) %s", what, ret, mach_error_string(ret));
}

static void ledger_free_report(struct ledger_report *rpt) {
	free(rpt->data);
	free(rpt);
}

static int ledger_pop_report(struct ledger_hid *dev, unsigned char *data, size_t length) {
	struct ledger_report *rpt = dev->reports;
	size_t n = length < rpt->len ? length : rpt->len;
	if (data != NULL && n > 0)
		memcpy(data, rpt->data, n);
	dev->reports = rpt->next;
	ledger_free_report(rpt);
	return (int)n;
}

static void ledger_report_callback(void *context, IOReturn result, void *sender,
	IOHIDReportType report_type, uint32_t report_id, uint8_t *report, CFIndex report_length) {
	struct ledger_hid *dev = context;
	struct ledger_report *rpt;

	(void)result;
	(void)sender;
	(void)report_type;
	(void)report_id;
	if (report_length <= 0)
		return;

	rpt = calloc(1, sizeof(*rpt));
	if (rpt == NULL)
		return;
	rpt->data = calloc(1, (size_t)report_length);
	if (rpt->data == NULL) {
		free(rpt);
		return;
	}
	memcpy(rpt->data, report, (size_t)report_length);
	rpt->len = (size_t)report_length;

	pthread_mutex_lock(&dev->mutex);
	if (dev->reports == NULL) {
		dev->reports = rpt;
	} else {
		struct ledger_report *cur = dev->reports;
		int queued = 0;
		while (cur->next != NULL) {
			cur = cur->next;
			queued++;
		}
		cur->next = rpt;
		if (queued > 30)
			ledger_pop_report(dev, NULL, 0);
	}
	pthread_cond_signal(&dev->cond);
	pthread_mutex_unlock(&dev->mutex);
}

static void ledger_removal_callback(void *context, IOReturn result, void *sender) {
	struct ledger_hid *dev = context;
	(void)result;
	(void)sender;
	dev->disconnected = 1;
	if (dev->run_loop != NULL)
		CFRunLoopStop(dev->run_loop);
}

static void ledger_stop_callback(void *context) {
	struct ledger_hid *dev = context;
	CFRunLoopStop(dev->run_loop);
}

static void *ledger_read_thread(void *param) {
	struct ledger_hid *dev = param;
	CFRunLoopSourceContext ctx;

	IOHIDDeviceScheduleWithRunLoop(dev->handle, CFRunLoopGetCurrent(), dev->run_loop_mode);

	memset(&ctx, 0, sizeof(ctx));
	ctx.version = 0;
	ctx.info = dev;
	ctx.perform = ledger_stop_callback;
	dev->source = CFRunLoopSourceCreate(kCFAllocatorDefault, 0, &ctx);
	dev->run_loop = CFRunLoopGetCurrent();
	if (dev->source != NULL)
		CFRunLoopAddSource(dev->run_loop, dev->source, dev->run_loop_mode);
	ledger_barrier_wait(&dev->barrier);
	if (dev->source == NULL)
		goto done;

	while (!dev->shutdown && !dev->disconnected) {
		SInt32 code = CFRunLoopRunInMode(dev->run_loop_mode, 1000, FALSE);
		if (code == kCFRunLoopRunTimedOut || code == kCFRunLoopRunHandledSource)
			continue;
		break;
	}

done:

	pthread_mutex_lock(&dev->mutex);
	pthread_cond_broadcast(&dev->cond);
	pthread_mutex_unlock(&dev->mutex);
	ledger_barrier_wait(&dev->shutdown_barrier);
	return NULL;
}

static int ledger_serial_matches(IOHIDDeviceRef device, const char *serial) {
	char buf[256];
	CFTypeRef ref;
	if (serial == NULL || serial[0] == '\0')
		return 1;
	ref = IOHIDDeviceGetProperty(device, CFSTR(kIOHIDSerialNumberKey));
	if (ref == NULL || CFGetTypeID(ref) != CFStringGetTypeID())
		return 0;
	if (!CFStringGetCString((CFStringRef)ref, buf, sizeof(buf), kCFStringEncodingUTF8))
		return 0;
	return strcmp(buf, serial) == 0;
}

static void ledger_pump(void) {
	SInt32 res;
	do {
		res = CFRunLoopRunInMode(kCFRunLoopDefaultMode, 0.001, FALSE);
	} while (res != kCFRunLoopRunFinished && res != kCFRunLoopRunTimedOut);
}

struct ledger_hid *ledger_hid_open(unsigned short vendor, unsigned short product,
	unsigned short usage_page, const char *serial) {
	struct ledger_hid *dev;
	CFSetRef device_set = NULL;
	IOHIDDeviceRef *devices = NULL;
	CFIndex count, i;
	IOHIDDeviceRef match = NULL;
	IOHIDDeviceRef fallback = NULL;
	IOReturn ret;
	char mode[32];

	dev = calloc(1, sizeof(*dev));
	if (dev == NULL)
		return NULL;
	pthread_mutex_init(&dev->mutex, NULL);
	pthread_cond_init(&dev->cond, NULL);
	ledger_barrier_init(&dev->barrier, 2);
	ledger_barrier_init(&dev->shutdown_barrier, 2);

	dev->mgr = IOHIDManagerCreate(kCFAllocatorDefault, kIOHIDOptionsTypeNone);
	if (dev->mgr == NULL) {
		ledger_set_err(dev, "IOHIDManagerCreate failed");
		return dev;
	}
	IOHIDManagerSetDeviceMatching(dev->mgr, NULL);
	dev->enumerate_loop = CFRunLoopGetCurrent();
	IOHIDManagerScheduleWithRunLoop(dev->mgr, dev->enumerate_loop, kCFRunLoopDefaultMode);
	ledger_pump();

	device_set = IOHIDManagerCopyDevices(dev->mgr);
	if (device_set == NULL) {
		ledger_set_err(dev, "IOHIDManagerCopyDevices returned nothing");
		return dev;
	}
	count = CFSetGetCount(device_set);
	if (count == 0) {
		CFRelease(device_set);
		ledger_set_err(dev, "no HID interface with the Ledger usage page");
		return dev;
	}
	devices = calloc((size_t)count, sizeof(*devices));
	if (devices == NULL) {
		CFRelease(device_set);
		ledger_set_err(dev, "out of memory");
		return dev;
	}
	CFSetGetValues(device_set, (const void **)devices);
	for (i = 0; i < count; i++) {
		unsigned short vid = (unsigned short)ledger_int_prop(devices[i], CFSTR(kIOHIDVendorIDKey));
		unsigned short pid = (unsigned short)ledger_int_prop(devices[i], CFSTR(kIOHIDProductIDKey));
		unsigned short page = (unsigned short)ledger_int_prop(devices[i], CFSTR(kIOHIDPrimaryUsagePageKey));
		if (vid == vendor && pid == product && page == usage_page) {
			if (fallback == NULL)
				fallback = devices[i];
			if (ledger_serial_matches(devices[i], serial)) {
				match = devices[i];
				break;
			}
		}
	}
	if (match == NULL)
		match = fallback;
	if (match == NULL) {
		free(devices);
		CFRelease(device_set);
		ledger_set_err(dev, "no HID interface with the Ledger usage page");
		return dev;
	}
	CFRetain(match);
	free(devices);
	CFRelease(device_set);
	dev->handle = match;

	ret = IOHIDDeviceOpen(dev->handle, kIOHIDOptionsTypeNone);
	if (ret != kIOReturnSuccess) {
		ledger_set_io_err(dev, "IOHIDDeviceOpen", ret);
		return dev;
	}

	dev->max_input = ledger_int_prop(dev->handle, CFSTR(kIOHIDMaxInputReportSizeKey));
	if (dev->max_input < 64)
		dev->max_input = 64;
	dev->input_buf = calloc((size_t)dev->max_input, 1);
	if (dev->input_buf == NULL) {
		ledger_set_err(dev, "out of memory");
		return dev;
	}
	snprintf(mode, sizeof(mode), "JarvisLedger_%p", (void *)dev->handle);
	dev->run_loop_mode = CFStringCreateWithCString(NULL, mode, kCFStringEncodingASCII);
	if (dev->run_loop_mode == NULL) {
		ledger_set_err(dev, "failed to create the HID run loop mode");
		return dev;
	}
	IOHIDDeviceRegisterInputReportCallback(dev->handle, dev->input_buf, dev->max_input,
		ledger_report_callback, dev);
	IOHIDDeviceRegisterRemovalCallback(dev->handle, ledger_removal_callback, dev);

	if (pthread_create(&dev->thread, NULL, ledger_read_thread, dev) != 0) {
		ledger_set_err(dev, "failed to start the HID read thread");
		return dev;
	}
	dev->thread_started = 1;
	ledger_barrier_wait(&dev->barrier);
	if (dev->source == NULL) {
		ledger_set_err(dev, "failed to create the HID run loop source");
		return dev;
	}
	dev->err[0] = '\0';
	return dev;
}

const char *ledger_hid_error(struct ledger_hid *dev) {
	if (dev == NULL || dev->err[0] == '\0')
		return "unknown HID failure";
	return dev->err;
}

int ledger_hid_ok(struct ledger_hid *dev) {
	return dev != NULL && dev->handle != NULL && dev->err[0] == '\0';
}

int ledger_hid_write(struct ledger_hid *dev, const unsigned char *data, size_t length) {
	const unsigned char *payload;
	CFIndex payload_len;
	IOReturn ret;
	unsigned char report_id;

	if (dev == NULL || dev->handle == NULL || data == NULL || length == 0)
		return -1;
	if (dev->disconnected) {
		ledger_set_err(dev, "device disconnected");
		return -1;
	}
	report_id = data[0];
	payload = data;
	payload_len = (CFIndex)length;
	if (report_id == 0x00) {
		payload = data + 1;
		payload_len = (CFIndex)length - 1;
	}
	ret = IOHIDDeviceSetReport(dev->handle, kIOHIDReportTypeOutput, report_id, payload, payload_len);
	if (ret != kIOReturnSuccess) {
		ledger_set_io_err(dev, "IOHIDDeviceSetReport", ret);
		return -1;
	}
	return (int)length;
}

int ledger_hid_read(struct ledger_hid *dev, unsigned char *data, size_t length) {
	int n = -1;
	if (dev == NULL || data == NULL || length == 0)
		return -1;
	pthread_mutex_lock(&dev->mutex);
	while (dev->reports == NULL && !dev->shutdown && !dev->disconnected) {
		if (pthread_cond_wait(&dev->cond, &dev->mutex) != 0)
			break;
	}
	if (dev->reports != NULL)
		n = ledger_pop_report(dev, data, length);
	else
		ledger_set_err(dev, "device closed while reading");
	pthread_mutex_unlock(&dev->mutex);
	return n;
}

void ledger_hid_close(struct ledger_hid *dev) {
	if (dev == NULL)
		return;
	if (dev->handle != NULL && dev->input_buf != NULL && !dev->disconnected) {
		IOHIDDeviceRegisterInputReportCallback(dev->handle, dev->input_buf, dev->max_input, NULL, dev);
		IOHIDDeviceRegisterRemovalCallback(dev->handle, NULL, dev);
		if (dev->run_loop != NULL && dev->run_loop_mode != NULL)
			IOHIDDeviceUnscheduleFromRunLoop(dev->handle, dev->run_loop, dev->run_loop_mode);
	}
	dev->shutdown = 1;
	if (dev->thread_started) {
		if (dev->source != NULL && dev->run_loop != NULL) {
			CFRunLoopSourceSignal(dev->source);
			CFRunLoopWakeUp(dev->run_loop);
		} else if (dev->run_loop != NULL) {
			CFRunLoopStop(dev->run_loop);
		}
		ledger_barrier_wait(&dev->shutdown_barrier);
		pthread_join(dev->thread, NULL);
	}
	if (dev->handle != NULL && !dev->disconnected)
		IOHIDDeviceClose(dev->handle, kIOHIDOptionsTypeNone);
	pthread_mutex_lock(&dev->mutex);
	while (dev->reports != NULL)
		ledger_pop_report(dev, NULL, 0);
	pthread_mutex_unlock(&dev->mutex);
	if (dev->handle != NULL)
		CFRelease(dev->handle);
	if (dev->mgr != NULL) {
		if (dev->enumerate_loop != NULL)
			IOHIDManagerUnscheduleFromRunLoop(dev->mgr, dev->enumerate_loop, kCFRunLoopDefaultMode);
		IOHIDManagerClose(dev->mgr, kIOHIDOptionsTypeNone);
		CFRelease(dev->mgr);
	}
	if (dev->run_loop_mode != NULL)
		CFRelease(dev->run_loop_mode);
	if (dev->source != NULL)
		CFRelease(dev->source);
	free(dev->input_buf);
	pthread_mutex_destroy(&dev->mutex);
	pthread_cond_destroy(&dev->cond);
	ledger_barrier_destroy(&dev->barrier);
	ledger_barrier_destroy(&dev->shutdown_barrier);
	free(dev);
}
*/
import "C"

import (
	"errors"
	"unsafe"

	kusb "github.com/karalabe/usb"
)

type darwinLedger struct {
	dev *C.struct_ledger_hid
}

func openLedgerDevice(info kusb.DeviceInfo) (kusb.Device, error) {
	var serial *C.char
	if info.Serial != "" {
		serial = C.CString(info.Serial)
		defer C.free(unsafe.Pointer(serial))
	}
	dev := C.ledger_hid_open(C.ushort(info.VendorID), C.ushort(info.ProductID), C.ushort(info.UsagePage), serial)
	if dev == nil {
		return nil, errors.New("ledger hid: out of memory")
	}
	if C.ledger_hid_ok(dev) == 0 {
		err := errors.New("ledger hid: " + C.GoString(C.ledger_hid_error(dev)))
		C.ledger_hid_close(dev)
		return nil, err
	}
	return &darwinLedger{dev: dev}, nil
}

func (d *darwinLedger) Close() error {
	if d.dev != nil {
		C.ledger_hid_close(d.dev)
		d.dev = nil
	}
	return nil
}

func (d *darwinLedger) Write(b []byte) (int, error) {
	if len(b) == 0 || d.dev == nil {
		return 0, nil
	}
	n := C.ledger_hid_write(d.dev, (*C.uchar)(unsafe.Pointer(&b[0])), C.size_t(len(b)))
	if n < 0 {
		return 0, errors.New("ledger hid: " + C.GoString(C.ledger_hid_error(d.dev)))
	}
	return int(n), nil
}

func (d *darwinLedger) Read(b []byte) (int, error) {
	if len(b) == 0 || d.dev == nil {
		return 0, nil
	}
	n := C.ledger_hid_read(d.dev, (*C.uchar)(unsafe.Pointer(&b[0])), C.size_t(len(b)))
	if n < 0 {
		return 0, errors.New("ledger hid: " + C.GoString(C.ledger_hid_error(d.dev)))
	}
	return int(n), nil
}
