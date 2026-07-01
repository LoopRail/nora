package main

import (
	"fmt"
	"log"

	"github.com/LoopRail/nora/internal/domain"
	"github.com/LoopRail/nora/internal/infrastructure/wallet"
)

func main() {
	mnemonic := "test test test test test test test test test test test junk"
	hd, err := wallet.NewHD(mnemonic)
	if err != nil {
		log.Fatal(err)
	}

	for i := uint32(0); i < 10; i++ {
		derived, err := hd.Derive(i, domain.SVM)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("index: %d, address: %s\n", i, derived.Address)
		fmt.Printf("private key: %s\n", derived.PrivateKey)
	}
}
