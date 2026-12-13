//go:build wasip1

package main

import (
	"errors"

	"github.com/navidrome/navidrome/plugins/pdk/go/host"
	"github.com/navidrome/navidrome/plugins/pdk/go/scheduler"
	"github.com/navidrome/navidrome/plugins/pdk/go/taskworker"
)

func (plugin) OnCallback(r scheduler.SchedulerCallbackRequest) error {
	return runtime().Tick(r.ScheduleID, r.Payload, r.IsRecurring)
}

func (plugin) OnTaskExecute(r taskworker.TaskExecuteRequest) (string, error) {
	return "", runtime().Execute(r.QueueName, r.Payload)
}

func schedule(cron, epoch, id string) error {
	if _, err := host.SchedulerScheduleRecurring(cron, epoch, id); err != nil {
		return errors.New("host scheduler registration failed")
	}
	return nil
}

func scheduleOnce(seconds int32, payload, id string) error {
	if _, err := host.SchedulerScheduleOneTime(seconds, payload, id); err != nil {
		return errors.New("host one-shot registration failed")
	}
	return nil
}

func cancelSchedule(id string) error {
	if err := host.SchedulerCancelSchedule(id); err != nil {
		return errors.New("host scheduler cancellation failed")
	}
	return nil
}

func createQueue(name string) error {
	if err := host.TaskCreateQueue(name, host.QueueConfig{Concurrency: 1}); err != nil {
		return errors.New("host queue registration failed")
	}
	return nil
}

func enqueue(queue string, payload []byte) (string, error) {
	id, err := host.TaskEnqueue(queue, payload)
	if err != nil || id == "" {
		return "", errors.New("host task enqueue failed")
	}
	return id, nil
}

func taskStatus(id string) (string, error) {
	task, err := host.TaskGet(id)
	if err != nil || task == nil {
		return "", errors.New("host task status unavailable")
	}
	return task.Status, nil
}
