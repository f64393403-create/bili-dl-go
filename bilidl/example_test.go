package bilidl_test

import (
	"context"
	"fmt"
	"log"

	"github.com/f64393403-create/bili-dl-go/bilidl"
)

func ExampleDownload() {
	ctx := context.Background()
	res, err := bilidl.Download(ctx, "https://www.bilibili.com/video/BV1xx411c7mD", bilidl.Options{
		Mode:     bilidl.ModeAll, // MP4 video + lossless faststart M4A audio
		VideoDir: "./videos",
		AudioDir: "./audio",
		OnProgress: func(ev bilidl.ProgressEvent) {
			if ev.Done {
				fmt.Printf("[%d/%d %s] %s\n", ev.StageIndex, ev.StageTotal, ev.StageLabel, ev.Detail)
			}
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("MP4:", res.OutputPath, "M4A:", res.AudioPath)
}

func ExampleImportCookieFile() {
	// Supports both 7-column Netscape files and raw "SESSDATA=...; bili_jct=..." header cookie.txt files.
	status, err := bilidl.ImportCookieFile("./cookie.txt", "")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("Logged in as:", status.Username)
}
